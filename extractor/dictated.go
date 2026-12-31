package extractor

import (
	"regexp"
	"strings"
)

const (
	dictatedConfidence = 0.9 // o prompt reserva essa faixa para o que o pedido afirma
	wordStem           = 5   // "permite" e "permitir" contam como a mesma palavra
	minWord            = 4
)

var (
	numbers       = regexp.MustCompile(`\d+(?:[.,]\d+)*`)
	thousands     = regexp.MustCompile(`[.,](\d{3})\b`)
	zeroDecimals  = regexp.MustCompile(`[.,]0+$`)
	wordSeparator = regexp.MustCompile(`[^\p{L}\p{N}]+`)
)

// Dictated diz se o usuário afirmou o fato no próprio pedido. Não confia na avaliação do modelo: todo número do item precisa
// estar no trecho citado do pedido ou no fato que ele troca, e o que há de novo no título precisa ter sido dito.
func (it Item) Dictated(e Episode) bool {
	if it.Doubtful || (it.Op != "ADD" && it.Op != "SUPERSEDE") || it.Confidence < dictatedConfidence {
		return false
	}
	var said, target string
	for _, ev := range it.Evidence {
		if ev.Source == SourceRequest {
			said += " " + ev.Quote
		}
	}
	if said == "" || strings.Contains(said, "?") {
		return false // pergunta não é ordem
	}
	if it.TargetRef != nil {
		for _, f := range e.ActiveFacts {
			if f.Ref == *it.TargetRef {
				target = f.Title + " " + f.Body
			}
		}
	}
	saidNumbers, targetNumbers := numberSet(said), numberSet(target)
	for n := range numberSet(it.Title + " " + it.Body) {
		if !saidNumbers[n] && !targetNumbers[n] {
			return false
		}
	}
	saidWords, targetWords := stems(said), stems(target)
	fresh, heard := 0, 0
	for w := range stems(it.Title) {
		if targetWords[w] {
			continue
		}
		fresh++
		if saidWords[w] {
			heard++
		}
	}
	// Sem nada novo no título em relação ao fato antigo, a troca não tem o que provar: fica para a pessoa.
	if target != "" && fresh == 0 {
		return false
	}
	return heard > 0 && heard*2 >= fresh
}

func numberSet(text string) map[string]bool {
	out := map[string]bool{}
	for _, n := range numbers.FindAllString(text, -1) {
		out[strings.ReplaceAll(zeroDecimals.ReplaceAllString(thousands.ReplaceAllString(n, "$1"), ""), ",", ".")] = true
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
