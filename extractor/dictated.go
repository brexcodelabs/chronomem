package extractor

import (
	"maps"
	"math"
	"regexp"
	"strconv"
	"strings"
)

const (
	dictatedConfidence = 0.7 // abaixo disso o próprio modelo desconfia; acima, quem decide é a conferência com o pedido
	wordStem           = 5   // "permite" e "permitir" contam como a mesma palavra
	minWord            = 4
)

var (
	numbers      = regexp.MustCompile(`\d+(?:[.,]\d+)*`)
	thousands    = regexp.MustCompile(`[.,](\d{3})\b`)
	zeroDecimals = regexp.MustCompile(`[.,]0+$|([.,]\d*[1-9])0+$`) // 15,00 é 15 e 0.10 é 0.1
	withUnit     = regexp.MustCompile(`(\d+(?:[.,]\d+)*)\s*(%|por cento|mil\b|segundos?\b|minutos?\b|horas?\b)`)
	// Contradição só vira troca quando o pedido diz que o valor mudou. Sem isso pode ser citação de um valor antigo.
	changeWords   = regexp.MustCompile(`\b(agora|pass(a|am|ou|aram)|mud(a|ou|ar|e|amos)|troc(a|ou|ar|que|amos)|aument(a|ou|ar|e)|diminu(i|iu|ir|a)|reduz(iu|ir)?|sub(iu|ir)|sobe|limit(a|ou)|baix(ou|ar)|vir(a|ou)|deix(a|ou) de|em vez de|no lugar de|volt(a|ou|ar))\b`)
	hedgeWords    = regexp.MustCompile(`\?|\b(talvez|acho|achei|sera que|e se|quem sabe|nao sei)\b`)
	wordSeparator = regexp.MustCompile(`[^\p{L}\p{N}]+`)
)

// Dictated diz se o usuário afirmou o fato no próprio pedido. Não confia na avaliação do modelo: todo número do item precisa
// estar no trecho citado do pedido ou no fato que ele troca, e o que há de novo nele precisa ter sido dito.
func (it Item) Dictated(e Episode) bool {
	if it.Op == "CONFIRM" || it.Confidence < dictatedConfidence {
		return false
	}
	said := it.said()
	var target *ActiveFact
	plain := withoutAccent.Replace(strings.ToLower(said))
	if said == "" || hedgeWords.MatchString(plain) || (it.Op == "CONTRADICTS" && !changeWords.MatchString(plain)) {
		return false // pergunta e palpite não são ordem
	}
	// O modelo falou em troca sem apontar o quê. Se o pedido também fala, existe um valor antigo que ninguém achou.
	if it.Doubtful && changeWords.MatchString(plain) {
		return false
	}
	if it.TargetRef != nil {
		for i, f := range e.ActiveFacts {
			if f.Ref == *it.TargetRef {
				target = &e.ActiveFacts[i]
			}
		}
	}
	saidNumbers, targetNumbers := withUnits(said), map[string]bool{}
	nearNumbers := map[string]bool{}
	saidWords, targetWords, titleWords := stems(said), map[string]bool{}, stems(it.Title)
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
	fresh, heard := news(titleWords, targetWords, saidWords)
	if fresh == 0 { // o título não mudou; a novidade está no corpo ("Limite por nível de conta")
		fresh, heard = news(stems(it.Body), targetWords, saidWords)
	}
	return heard > 0 && heard*2 >= fresh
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
	fresh := numberSet(it.Title)
	for w := range title {
		if !old[w] && !fresh[w] {
			added++
		}
	}
	// "Devolução de violão" e "Devolução de contrabaixo": uma palavra trocada só é a mesma regra se o pedido fala em mudança.
	// Sem número no título, a palavra trocada é o próprio valor: "grava no Cassandra" e "grava no ClickHouse".
	if len(numbers) > 0 && kept < total && added > 0 && !changeWords.MatchString(withoutAccent.Replace(strings.ToLower(it.said()))) {
		return false
	}
	return kept*2 > total
}

// O código costuma guardar o valor em outra unidade: 5% vira 0.05, 10 segundos vira 10000 ms.
var unitFactors = map[string][]float64{"%": {0.01}, "por cento": {0.01}, "mil": {1000}, "segundo": {1000}, "minuto": {60, 60_000}, "hora": {60, 3600, 3_600_000}}

func withUnits(text string) map[string]bool {
	out := numberSet(text)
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

// stems devolve as palavras com conteúdo e os números, sem acento e cortadas.
func stems(text string) map[string]bool {
	out := numberSet(text)
	for _, w := range wordSeparator.Split(withoutAccent.Replace(strings.ToLower(numbers.ReplaceAllString(text, " "))), -1) {
		if runes := []rune(w); len(runes) >= minWord {
			out[string(runes[:min(len(runes), wordStem)])] = true
		}
	}
	return out
}
