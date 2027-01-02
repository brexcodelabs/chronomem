package extractor

import (
	"maps"
	"regexp"
	"strings"
)

// listLabel é o "Regras:" que abre uma lista no pedido e viria junto com a primeira regra.
var listLabel = regexp.MustCompile(`(?i)^(as )?regras?( d[aeo]s? [\p{L} -]{1,40})?:\s*`)

// Dictate devolve o item que pode valer na hora. A decisão não depende do que o modelo escreve em volta da regra: frase do corpo que
// não se sustenta no pedido sai e, se o que sobra perde ou inverte alguma coisa, a regra fica com as palavras do usuário. O título do
// modelo ainda precisa trazer o valor e o assunto que o usuário disse.
func (it Item) Dictate(e Episode) (Item, bool) {
	out, ok := it.dictate(e)
	if ok {
		out = out.withoutExtras(e)
	}
	return out, ok
}

// withoutExtras tira do corpo o que o modelo acrescentou a partir do código: ", com controles de página anterior e próxima" é verdade,
// mas não foi dito, e entraria como regra do usuário. Só sai trecho depois de vírgula ou frase seguinte em que quase nada foi dito.
func (it Item) withoutExtras(e Episode) Item {
	known := stems(e.UserRequest + " " + it.Title) // o pedido inteiro: o modelo às vezes junta duas regras e cita só uma
	if at := it.target(e); at >= 0 {
		maps.Copy(known, stems(e.ActiveFacts[at].Title+" "+e.ActiveFacts[at].Body))
	}
	extra := func(text string) bool {
		fresh, _ := news(stems(text), known, nil)
		heard := len(stems(text)) - fresh
		return fresh >= 2 && heard*2 < fresh
	}
	var body []string
	for i, sentence := range sentences(it.Body) {
		if i > 0 && extra(sentence) {
			continue
		}
		clauses := strings.Split(sentence, ", ")
		kept := clauses[:1]
		for _, c := range clauses[1:] {
			if !extra(c) {
				kept = append(kept, c)
			}
		}
		text := strings.Join(kept, ", ")
		if len(kept) < len(clauses) && !sentenceEnd.MatchString(text) {
			text += "."
		}
		body = append(body, text)
	}
	if plain := it.with(it.Title, strings.Join(body, " ")); plain.Dictated(e) && !plain.loses(e) {
		return plain
	}
	return it
}

func (it Item) dictate(e Episode) (Item, bool) {
	// O código mostra que só o nome mudou: a regra antiga com o nome novo não depende do título do modelo e não perde o "acima de R$ 500".
	named := it.with(it.renamed, it.renamed+".")
	renamed := it.renamed != "" && named.Dictated(e) && !named.loses(e)
	if it.Dictated(e) && !(renamed && it.dropsNumber(e)) {
		return it, true
	}
	if renamed {
		return named, true
	}
	said := strings.TrimSpace(listLabel.ReplaceAllString(strings.TrimSpace(it.context(e.UserRequest)), ""))
	if said == "" {
		return it, false
	}
	// Sem a primeira frase, "Período acima disso é recusado" fica sem dizer acima de quê.
	headless := false
	var body []string
	for i, sentence := range sentences(it.Body) {
		if only := it.with(it.Title, sentence); only.Dictated(e) {
			body = append(body, sentence)
		} else if i == 0 {
			headless = true
		}
	}
	if plain := it.with(it.Title, strings.Join(body, " ")); len(body) > 0 && !headless && plain.Dictated(e) && !plain.loses(e) {
		return plain, true
	}
	// Com o corpo copiado do pedido, um título que perdeu o "não" passaria despercebido: ele é conferido sozinho.
	if plain := it.with(it.Title, said); sameLimits(said, it.Title, "", "") && plain.Dictated(e) && !plain.loses(e) {
		return plain, true
	}
	quoted := it.with(said, said)
	if len([]rune(said)) <= maxTitle && it.titleHeard(e) && quoted.Dictated(e) && !quoted.loses(e) {
		return quoted, true
	}
	return it, false
}

// Order é Ordered sem depender do corpo: o título já foi conferido com o código e com o pedido.
func (it Item) Order(e Episode) (Item, bool) {
	if ordered, ok := it.Ordered(e); ok {
		return ordered, true
	}
	if plain, ok := it.with(it.Title, it.Title+".").Ordered(e); ok && !plain.loses(e) {
		return plain, true
	}
	if named := it.with(it.renamed, it.renamed+"."); it.renamed != "" {
		if ordered, ok := named.Ordered(e); ok && !named.loses(e) {
			return ordered, true
		}
	}
	return it, false
}

// dropsNumber diz se o título e o corpo deixaram para trás um número da regra antiga sem pôr outro no lugar.
func (it Item) dropsNumber(e Episode) bool {
	at := it.target(e)
	if at < 0 {
		return false
	}
	old, text := numberSet(e.ActiveFacts[at].Title), numberSet(it.Title+" "+it.Body)
	return missing(old, text) && !missing(text, old)
}

func (it Item) with(title, body string) Item {
	it.Title, it.Body = title, body
	return it
}

func sentences(text string) []string {
	var out []string
	from := 0
	for _, end := range append(sentenceEnd.FindAllStringIndex(text, -1), []int{len(text), len(text)}) {
		if s := strings.TrimSpace(text[from:end[1]]); s != "" {
			out = append(out, s)
		}
		from = end[1]
	}
	return out
}

// titleHeard diz se o título do modelo só tem números ditos ou já gravados e se o usuário falou do assunto dele.
func (it Item) titleHeard(e Episode) bool {
	it = it.withoutStart(e.OccurredAt)
	said, known := it.said(), map[string]bool{}
	if at := it.target(e); at >= 0 {
		known = withUnits(e.ActiveFacts[at].Title + " " + e.ActiveFacts[at].Body)
		maps.Copy(known, stems(e.ActiveFacts[at].Title+" "+e.ActiveFacts[at].Body))
	}
	numbersSaid, words := spokenNumbers(said), stems(it.context(e.UserRequest))
	maps.Copy(words, numbersSaid)
	for n := range numberSet(it.Title) {
		if !numbersSaid[n] && !known[n] {
			return false
		}
	}
	fresh, heard := news(stems(it.Title), known, words)
	return heard > 0 && heard*2 >= fresh
}

// loses diz se o texto encurtado apagaria parte da regra que ele troca. "Bronze 1000, prata 5000, ouro 20000" não pode virar só a
// frase do ouro, e uma exceção gravada não some porque o pedido não falou nela.
func (it Item) loses(e Episode) bool {
	at := it.target(e)
	if at < 0 {
		return false
	}
	old, text := e.ActiveFacts[at].Title+" "+e.ActiveFacts[at].Body, it.Title+" "+it.Body
	kept, derived, lost := withUnits(text), unitValues(old), 0
	for n := range numberSet(old) {
		if !kept[n] && !derived[n] {
			lost++
		}
	}
	if lost > 1 {
		return true
	}
	for _, l := range limits {
		if l.said.MatchString(plainText(old)) && !l.meant.MatchString(plainText(text)) {
			return true
		}
	}
	return false
}
