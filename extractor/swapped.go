package extractor

import (
	"regexp"
	"slices"
	"strings"
)

var literal = regexp.MustCompile(`'[^']+'|"[^"]+"`)

// swappedLine acha a única linha em que um nome entre aspas deu lugar a outro: canal = 'sms' vira canal = 'whatsapp'. O nome antigo
// precisa estar na regra trocada e em nenhuma outra, e o novo, no título do item. Isso diz qual regra mudou mesmo quando o usuário
// usou outras palavras para o assunto.
func (it Item) swappedLine(e Episode) (string, bool) {
	at := it.target(e)
	if at < 0 || !changeWords.MatchString(plainText(e.UserRequest)) {
		return "", false
	}
	var found []string
	removed := map[string][]string{}
	previous := ""
	for raw := range strings.Lines(e.Diff) {
		if len(raw) < 2 {
			continue
		}
		line := strings.TrimSpace(raw[1:])
		skeleton := literal.ReplaceAllString(line, "#")
		switch {
		case strings.HasPrefix(raw, "--- ") || strings.HasPrefix(raw, "@@"):
			clear(removed)
		case strings.HasPrefix(raw, "+++ ") && strings.HasPrefix(previous, "--- "):
		case raw[0] == '-':
			removed[skeleton] = append(removed[skeleton], line)
		case raw[0] == '+':
			for _, old := range removed[skeleton] {
				if it.namesSwap(old, line, e.ActiveFacts, at) {
					found = append(found, line)
				}
			}
		}
		previous = raw
	}
	if len(found) != 1 || len([]rune(found[0])) < minQuote || len([]rune(found[0])) > maxQuote {
		return "", false
	}
	return found[0], true
}

func (it Item) namesSwap(old, line string, facts []ActiveFact, target int) bool {
	was, now := literal.FindAllString(old, -1), literal.FindAllString(line, -1)
	changed := -1
	for i := range min(len(was), len(now)) {
		if was[i] == now[i] {
			continue
		}
		if changed >= 0 {
			return false // duas trocas na mesma linha: não dá para saber qual é a da regra
		}
		changed = i
	}
	if changed < 0 || !mentions(it.Title, now[changed]) || mentions(facts[target].Title, now[changed]) {
		return false
	}
	for i, f := range facts {
		if mentions(f.Title+" "+f.Body, was[changed]) != (i == target) {
			return false
		}
	}
	return true
}

func (it Item) target(e Episode) int {
	if it.TargetRef == nil {
		return -1
	}
	return slices.IndexFunc(e.ActiveFacts, func(f ActiveFact) bool { return f.Ref == *it.TargetRef })
}

// mentions diz se o texto traz, como palavras inteiras, tudo o que está no nome.
func mentions(text, name string) bool {
	words, some := wordSeparator.Split(plainText(text), -1), false
	for _, w := range wordSeparator.Split(plainText(name), -1) {
		if w == "" {
			continue
		}
		if some = true; !slices.Contains(words, w) {
			return false
		}
	}
	return some
}

// quoteRequest completa a prova quando o modelo citou só o código de uma mudança que o pedido também diz. Escolhe a frase do pedido
// que fala em mudança e traz todo número novo do título; Dictated ainda confere o resto.
func (it Item) quoteRequest(e Episode) []Evidence {
	at := it.target(e)
	if at < 0 || it.Op == "CONFIRM" || it.said() != "" {
		return nil
	}
	fresh, known := numberSet(it.Title), numberSet(e.ActiveFacts[at].Title)
	for n := range known {
		delete(fresh, n)
	}
	if len(fresh) == 0 {
		return nil
	}
	for line := range strings.Lines(e.UserRequest) {
		from := 0
		for _, end := range append(sentenceEnd.FindAllStringIndex(line, -1), []int{len(line), len(line)}) {
			ev := Evidence{Source: SourceRequest, Quote: strings.TrimSpace(line[from:end[1]])}
			from = end[1]
			if len([]rune(ev.Quote)) <= maxQuote && changeWords.MatchString(plainText(ev.Quote)) && !missing(fresh, spokenNumbers(ev.Quote)) && e.supports(ev) == nil {
				return []Evidence{ev}
			}
		}
	}
	return nil
}
