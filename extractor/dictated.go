package extractor

import (
	"fmt"
	"maps"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	dictatedConfidence = 0.6 // abaixo disso o próprio modelo desconfia; acima, quem decide é a conferência com o pedido
	wordStem           = 5   // "permite" e "permitir" contam como a mesma palavra
	minWord            = 4
)

var (
	numbers      = regexp.MustCompile(`\d+(?:[.,]\d+)*`)
	thousands    = regexp.MustCompile(`[.,](\d{3})\b`)
	zeroDecimals = regexp.MustCompile(`[.,]0+$|([.,]\d*[1-9])0+$`) // 15,00 é 15 e 0.10 é 0.1
	withUnit     = regexp.MustCompile(`(\d+(?:[.,]\d+)*)\s*(%|por cento|mil\b|segundos?\b|minutos?\b|horas?\b)`)
	// Contradição só vira troca quando o pedido diz que o valor mudou. Sem isso pode ser citação de um valor antigo.
	changeWords = regexp.MustCompile(`\b(agora|pass(a|am|ou|aram)|mud(a|ou|ar|e|amos)|troc(a|ou|ar|amos)|troqu(e|em)|aument(a|ou|ar|e)|diminu(i|iu|ir|a)|reduz(iu|ir)?|sub(iu|ir)|sobe|cai(u|em|ram)? (para|pra|a)|limit(a|ou)|baix(ou|ar)|vir(a|ou)|deix(a|ou) de|em vez de|no lugar de|volt(a|ou|ar|am)|desfa(z|ca|zer)|revert(a|e|er)|liber(a|e|ar|ou)|ped(iu|iram)|exigi(u|ram)|substitu(i|a|ir|iu)|mov(a|er|eu|emos)|migr(a|ou|ar|e|amos)|ninguem mais|nao \w+ mais|como (era|estava)( antes)?)\b`)
	// Mais forte que "agora": o pedido fala em pôr uma coisa no lugar de outra.
	swapWords     = regexp.MustCompile(`\b(troc(a|ou|ar|amos)|troqu(e|em)|substitu(i|a|ir|iu)|mov(a|er|eu|emos)|migr(a|ou|ar|e|amos)|em vez de|no lugar de)\b`)
	hedgeWords    = regexp.MustCompile(`\?|\b(talvez|acho|achei|sera que|e se|quem sabe|nao sei)\b`)
	wordSeparator = regexp.MustCompile(`[^\p{L}\p{N}]+`)
)

// Dictated diz se o usuário afirmou o fato no próprio pedido. Não confia na avaliação do modelo: todo número do item precisa
// estar no trecho citado do pedido ou no fato que ele troca, e o que há de novo nele precisa ter sido dito.
func (it Item) Dictated(e Episode) bool {
	if it.Op == "CONFIRM" || it.Unquoted || it.Confidence < dictatedConfidence {
		return false
	}
	it = it.withoutStart(e.OccurredAt)
	said, context := it.said(), it.context(e.UserRequest)
	var target *ActiveFact
	plain := plainText(context)
	if said == "" || !it.saidDate(context, e.OccurredAt) || hedgeWords.MatchString(plain) || (it.Op == "CONTRADICTS" && !changeWords.MatchString(plain)) {
		return false // pergunta e palpite não são ordem
	}
	// O modelo falou em troca sem apontar o quê. Se o pedido também fala, existe um valor antigo que ninguém achou.
	if it.Doubtful && len(e.ActiveFacts) > 0 && changeWords.MatchString(plain) {
		return false
	}
	if it.TargetRef != nil {
		for i, f := range e.ActiveFacts {
			if f.Ref == *it.TargetRef {
				target = &e.ActiveFacts[i]
			}
		}
	}
	old := ""
	if target != nil {
		old = target.Title + " " + target.Body
	}
	if !sameLimits(context, it.Title, it.Body, old) {
		return false
	}
	saidNumbers, targetNumbers := spokenNumbers(said), map[string]bool{}
	saidWords, targetWords, titleWords := stems(context), map[string]bool{}, stems(it.Title) // o modelo pode citar só o valor e deixar o assunto fora
	maps.Copy(saidWords, saidNumbers)                                                        // "uma vez por hora" diz o 1 do título
	nearNumbers := map[string]bool{}
	if target != nil {
		targetNumbers, targetWords = withUnits(target.Title+" "+target.Body), stems(target.Title+" "+target.Body)
		if !it.SameSubject(target.Title) {
			return false
		}
	}
	// O corpo pode citar o valor de uma regra vizinha já gravada; o título não.
	for _, f := range e.ActiveFacts {
		if near, _ := news(stems(f.Title), titleWords, nil); near < len(stems(f.Title)) {
			maps.Copy(nearNumbers, withUnits(f.Title+" "+f.Body))
		}
	}
	for n := range numberSet(it.Title) {
		if !saidNumbers[n] && !targetNumbers[n] {
			return false
		}
	}
	for n := range numberSet(it.Body) {
		if !saidNumbers[n] && !targetNumbers[n] && !nearNumbers[n] {
			return false
		}
	}
	if target != nil && fullyHeard(titleWords, saidWords) && changeWords.MatchString(plain) {
		return true // o título inteiro foi dito: "só o administrador exclui, como era antes" não traz palavra nova
	}
	// "Voltam para o S3": o nome já estava no corpo da regra antiga, mas é ele que muda o título, e o usuário o disse.
	if target != nil && changeWords.MatchString(plain) {
		if fresh, heard := news(titleWords, stems(target.Title), saidWords); fresh > 0 && heard == fresh {
			return true
		}
	}
	fresh, heard := news(titleWords, targetWords, saidWords)
	if fresh == 0 { // o título não mudou; a novidade está no corpo ("Limite por nível de conta")
		fresh, heard = news(stems(it.Body), targetWords, saidWords)
	}
	return heard > 0 && heard*2 >= fresh
}

func fullyHeard(title, said map[string]bool) bool {
	for w := range title {
		if !said[w] {
			return false
		}
	}
	return len(title) > 0
}

func plainText(text string) string { return withoutAccent.Replace(strings.ToLower(text)) }

var sentenceEnd = regexp.MustCompile(`[.!?;](?:\s|$)`)

// context devolve as frases inteiras do pedido de onde saíram as citações. "pode parcelar" pode ter vindo de "não pode parcelar".
func (it Item) context(request string) string {
	var out []string
	for _, ev := range it.Evidence {
		if ev.Source != SourceRequest {
			continue
		}
		quote, found := collapse(ev.Quote), collapse(ev.Quote)
		for _, text := range append(strings.Split(request, "\n"), request) {
			text = collapse(text)
			at := strings.Index(text, quote)
			if at < 0 {
				continue
			}
			from, to := 0, len(text)
			for _, end := range sentenceEnd.FindAllStringIndex(text, -1) {
				if end[1] <= at {
					from = end[1]
				}
				if end[1] >= at+len(quote) {
					to = end[1]
					break
				}
			}
			found = text[from:to]
			break
		}
		out = append(out, found)
	}
	return strings.Join(out, " ")
}

// limit é um tipo de palavra que inverte ou restringe uma regra. said é a forma direta; meant inclui os jeitos de dizer o mesmo.
type limit struct{ said, meant *regexp.Regexp }

var (
	limits = []limit{
		{regexp.MustCompile(`\b(nao|nunca|jamais|sem|nem|nenhum|nenhuma|proib\w*)\b`),
			regexp.MustCompile(`\b(nao|nunca|jamais|sem|nem|nenhum|nenhuma|proib\w*|ved(a|ad)\w*|imped\w*|bloque\w*|recus\w*|inativ\w*|parad\w*|ocios\w*|ausen\w*|falt\w*|dispens\w*|isent\w*|deix\w*)\b`)},
		{regexp.MustCompile(`\b(exceto|salvo|a nao ser|com excecao|menos (o|a|os|as|em|no|na|nos|nas|para|quem))\b`),
			regexp.MustCompile(`\b(exceto|salvo|a nao ser|excecao|excecoes|excet\w*|exclu\w*|menos|nao)\b`)},
		{regexp.MustCompile(`\b(so|somente|apenas|exclusiv\w*)\b`),
			regexp.MustCompile(`\b(so|somente|apenas|exclusiv\w*|unic\w*|restri\w*|exig\w*|requer\w*|obrigat\w*|minim\w*|precisa\w*|limit\w*)\b`)},
	}
	// "agora é 5%, não 2%" e "só a partir de 350" não mudam o sentido do valor novo.
	oldValue  = regexp.MustCompile(`\bnao( (e|era|sao|sera|fica|vale))? mais( (e|por|com|de|em|no|na|os|as|o|a|r\$))*\s*(\d|quem\b)|\bnao( (e|era|sao|de|em|por|os|as|o|a|r\$))*\s*\d`)
	redundant = regexp.MustCompile(`\b(so|somente|apenas) (a partir|depois|apos|ate|com|quando|se)\b`)
	// "A auditoria não deixou: volta a valer 60" conta o motivo; a regra vem depois dos dois pontos.
	refused = regexp.MustCompile(`\bnao (\w+(ou|eu|iu)|foi)\b[^:;.]*:`)
	// "não mais por quem coordena" no pedido e "o supervisor não aprova mais" na regra dizem o mesmo: quem saiu.
	// "Não pode passar de 30 dias" é o jeito de dizer "no máximo 30 dias": a negação não inverte nada.
	overLimit = regexp.MustCompile(`\bnao (pode |podem |deve |devem )?(ultrapass\w*|exced\w*|super\w*|pass\w* de|dur\w* mais|ser maior\w*|ter mais)\b`)
	ceiling   = regexp.MustCompile(`\b(maxim\w*|limite|teto|ate)\b`)
	noLonger  = regexp.MustCompile(`\bnao( \w+){0,3} mais\b`)
)

// sameLimits recusa a regra que perdeu ou ganhou uma negação, uma exceção ou um "só" em relação ao que o usuário disse.
func sameLimits(said, title, body, old string) bool {
	gone := noLonger.MatchString(oldValue.FindString(plainText(said)))
	heard := oldValue.ReplaceAllString(refused.ReplaceAllString(plainText(said), " "), " ")
	said = redundant.ReplaceAllString(heard, "$2")
	title, old = redundant.ReplaceAllString(plainText(title), "$2"), plainText(old)
	body = redundant.ReplaceAllString(plainText(body), "$2")
	if ceiling.MatchString(said) {
		title, body = overLimit.ReplaceAllString(title, "no maximo"), overLimit.ReplaceAllString(body, "no maximo")
	}
	if gone {
		body = withoutGone(title, body, old)
	}
	written := title + " " + body
	only := limits[len(limits)-1].said.MatchString(said)
	for i, l := range limits {
		if l.said.MatchString(said) && !l.meant.MatchString(written) {
			return false
		}
		if i == 0 && only {
			continue // "só o administrador exclui" já diz que os outros não excluem
		}
		if l.said.MatchString(written) && !l.meant.MatchString(heard) && !l.meant.MatchString(old) {
			return false
		}
	}
	return true
}

// withoutGone tira do corpo a negação sobre quem saiu. Se a frase fala do valor novo, ela pode estar invertida e continua na conferência.
func withoutGone(title, body, old string) string {
	known, fresh := stems(old), map[string]bool{}
	for w := range stems(title) {
		if !known[w] {
			fresh[w] = true
		}
	}
	var out []string
	for _, sentence := range sentences(body) {
		if !shares(stems(sentence), fresh) {
			sentence = noLonger.ReplaceAllString(sentence, " ")
		}
		out = append(out, sentence)
	}
	return strings.Join(out, " ")
}

var (
	months    = []string{"janeiro", "fevereiro", "marco", "abril", "maio", "junho", "julho", "agosto", "setembro", "outubro", "novembro", "dezembro"}
	dateWords = regexp.MustCompile(`\b(hoje|ontem|amanha|desde|dia \d|(segunda|terca|quarta|quinta|sexta|sabado|domingo)|semana|mes|ano|` + strings.Join(months, "|") + `)\b|\d/\d|\b20\d\d\b`)
	dayMonth  = regexp.MustCompile(`\b(\d{1,2})/(\d{1,2})\b`)
)

// Since é quando o fato começou a valer. Sem data, com data ilegível ou com a do próprio dia, vale o momento do turno.
func (it Item) Since(occurred time.Time) time.Time {
	at, ok := it.date(occurred)
	if !ok || sameDay(at, occurred) {
		return occurred
	}
	return at
}

func (it Item) date(occurred time.Time) (time.Time, bool) {
	if it.ValidFrom == nil {
		return time.Time{}, false
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05", time.DateOnly} {
		at, err := time.ParseInLocation(layout, strings.TrimSpace(*it.ValidFrom), time.Local)
		if err == nil && at.Year() >= 2000 && at.Before(occurred.AddDate(5, 0, 0)) {
			return at, true
		}
	}
	return time.Time{}, false
}

func sameDay(a, b time.Time) bool {
	return a.Local().Format(time.DateOnly) == b.Local().Format(time.DateOnly)
}

// withoutStart tira do texto a data em que o fato começa a valer. "A partir de agora é 2%" vira "2%, a partir de 31/12/2026", e os
// números da data faziam a regra ditada esperar. A data em si é conferida por saidDate.
func (it Item) withoutStart(occurred time.Time) Item {
	at := it.Since(occurred).Local()
	date := regexp.MustCompile(fmt.Sprintf(`(?i)\b(%s|0?%d/0?%d(/%d|/%02d)?|0?%dº? de %s( de %d)?)\b`, at.Format(time.DateOnly),
		at.Day(), at.Month(), at.Year(), at.Year()%100, at.Day(), strings.Replace(months[at.Month()-1], "marco", "mar[cç]o", 1), at.Year()))
	it.Title, it.Body = date.ReplaceAllString(it.Title, " "), date.ReplaceAllString(it.Body, " ")
	return it
}

// Repeats diz se o item só repete um fato gravado: mesmo assunto e nenhum número diferente.
func (it Item) Repeats(title, body string, occurred time.Time) bool {
	it = it.withoutStart(occurred)
	own, known := numberSet(it.Title), numberSet(title)
	return len(own) > 0 && maps.Equal(own, known) && !missing(numberSet(it.Body), numberSet(title+" "+body)) && it.SameSubject(title)
}

// saidDate confere a data do modelo com as palavras do pedido. "Semana que vem" depende de conta: quem confirma é a pessoa.
func (it Item) saidDate(said string, occurred time.Time) bool {
	if it.ValidFrom == nil {
		return true
	}
	at, ok := it.date(occurred)
	if !ok {
		return false
	}
	said = plainText(said)
	at = at.Local()
	switch {
	case sameDay(at, occurred):
		return !strings.Contains(said, "amanha") && !strings.Contains(said, "ontem")
	case sameDay(at, occurred.AddDate(0, 0, 1)) && strings.Contains(said, "amanha"),
		sameDay(at, occurred.AddDate(0, 0, -1)) && strings.Contains(said, "ontem"):
		return true
	}
	for _, m := range dayMonth.FindAllStringSubmatch(said, -1) {
		day, _ := strconv.Atoi(m[1]) // a expressão só deixa passar números
		month, _ := strconv.Atoi(m[2])
		if day == at.Day() && month == int(at.Month()) {
			return true
		}
	}
	return strings.Contains(said, at.Format(time.DateOnly)) || (strings.Contains(said, months[at.Month()-1]) &&
		(at.Day() == 1 || regexp.MustCompile(`\b0?`+strconv.Itoa(at.Day())+` de `).MatchString(said)))
}

func (it Item) said() string {
	var said string
	for _, ev := range it.Evidence {
		if ev.Source == SourceRequest {
			said += " " + ev.Quote
		}
	}
	return said
}

// news conta o que as palavras trazem além do fato antigo e quanto disso o usuário disse.
func news(words, known, said map[string]bool) (fresh, heard int) {
	for w := range words {
		if known[w] {
			continue
		}
		fresh++
		if said[w] {
			heard++
		}
	}
	return fresh, heard
}

// SameSubject evita que uma regra ditada encerre outra só porque o modelo deu às duas o mesmo assunto.
func (it Item) SameSubject(oldTitle string) bool {
	title, said := stems(it.Title), stems(it.said())
	total, kept, added := 0, 0, 0
	numbers, old := numberSet(oldTitle), stems(oldTitle)
	for w := range old {
		if numbers[w] {
			continue
		}
		total++
		if title[w] || said[w] {
			kept++
		}
	}
	if it.Swapped != "" && it.Swapped == oldTitle {
		return kept > 0
	}
	fresh := numberSet(it.Title)
	for w := range title {
		if !old[w] && !fresh[w] {
			added++
		}
	}
	// "Devolução de violão" e "Devolução de contrabaixo": uma palavra trocada só é a mesma regra se o pedido fala em mudança.
	// Sem número no título, a palavra trocada é o próprio valor: "grava no Cassandra" e "grava no ClickHouse".
	if len(numbers) > 0 && kept < total && added > 0 && !it.Commanded && !changeWords.MatchString(plainText(it.said())) {
		return false
	}
	// Quando o valor é um nome, ele some do título novo: "usa MongoDB" e "usa PostgreSQL". Se o pedido fala em troca, basta parte do resto.
	if len(numbers) == 0 && len(fresh) == 0 && it.TargetRef != nil && swapWords.MatchString(plainText(it.said())) {
		return kept > 0 && kept*3 >= total
	}
	return kept*2 > total
}

// O código costuma guardar o valor em outra unidade: 5% vira 0.05, 10 segundos vira 10000 ms.
var unitFactors = map[string][]float64{"%": {0.01}, "por cento": {0.01}, "mil": {1000}, "segundo": {1000}, "minuto": {60, 60_000}, "hora": {60, 3600, 3_600_000}}

func withUnits(text string) map[string]bool {
	out := numberSet(text)
	maps.Copy(out, unitValues(text))
	return out
}

// unitValues devolve o que cada número com unidade vale nas outras formas em que o código o guarda.
func unitValues(text string) map[string]bool {
	out := map[string]bool{}
	for _, m := range withUnit.FindAllStringSubmatch(strings.ToLower(text), -1) {
		value, err := strconv.ParseFloat(plainNumber(m[1]), 64)
		if err != nil {
			continue // versão ou data, como 1.2.3
		}
		for _, factor := range unitFactors[strings.TrimSuffix(m[2], "s")] {
			// Seis casas bastam para taxa e escondem o erro binário de 0.07.
			out[strconv.FormatFloat(math.Round(value*factor*1e6)/1e6, 'f', -1, 64)] = true
		}
	}
	return out
}

func plainNumber(n string) string {
	return strings.ReplaceAll(zeroDecimals.ReplaceAllString(thousands.ReplaceAllString(n, "$1"), "$1"), ",", ".")
}

func numberSet(text string) map[string]bool {
	out := map[string]bool{}
	for _, n := range numbers.FindAllString(text, -1) {
		out[plainNumber(n)] = true
	}
	return out
}

var units = map[string]string{"um": "1", "uma": "1", "dois": "2", "duas": "2", "tres": "3", "quatro": "4", "cinco": "5", "seis": "6", "sete": "7",
	"oito": "8", "nove": "9", "dez": "10", "doze": "12", "quinze": "15", "vinte": "20", "trinta": "30", "cem": "100"}

// spokenNumbers soma aos algarismos os números que o usuário escreveu por extenso. Só vale para o pedido: num título, "uma" é artigo.
// "Vinte e cinco" fica de fora, porque cada parte sozinha é outro número.
func spokenNumbers(said string) map[string]bool {
	out := withUnits(said)
	words := wordSeparator.Split(plainText(said), -1)
	for i, w := range words {
		n, ok := units[w]
		compound := (i > 0 && words[i-1] == "e") || (i+1 < len(words) && (words[i+1] == "e" || words[i+1] == "mil"))
		if ok && !compound {
			out[n] = true
		}
	}
	return out
}

// Palavras de três letras que não dizem nada sobre o assunto. As outras contam: "mel", "Zod", "SMS".
var shortWords = map[string]bool{"que": true, "com": true, "por": true, "dos": true, "das": true, "nos": true, "nas": true, "uma": true, "ate": true,
	"sem": true, "nao": true, "dia": true, "mes": true, "ano": true, "seu": true, "sua": true, "ser": true, "tem": true, "vai": true, "foi": true,
	"sai": true, "usa": true, "aos": true, "sao": true, "apos": true}

// stems devolve as palavras com conteúdo e os números, sem acento e cortadas.
func stems(text string) map[string]bool {
	out := numberSet(text)
	for _, w := range wordSeparator.Split(plainText(numbers.ReplaceAllString(text, " ")), -1) {
		if len(w) >= minWord-1 && !shortWords[w] {
			out[stem(w)] = true
		}
	}
	return out
}

func stem(word string) string {
	runes := []rune(plainText(word))
	if len(runes) > minWord && runes[len(runes)-1] == 's' {
		runes = runes[:len(runes)-1] // "horas" e "hora"
	}
	return string(runes[:min(len(runes), wordStem)])
}
