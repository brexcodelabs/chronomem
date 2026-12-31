package extractor

import (
	"maps"
	"regexp"
	"slices"
	"strings"
)

const orderReach = 5 // palavras entre a ordem e o assunto: "mude a regra do lembrete"

var (
	orderWords = regexp.MustCompile(`^(ajust(e|a|ar)|atualiz(e|a|ar)|mud(e|a|ar|ou|aram)|aplic(a|ar)|apliqu(e|em)|reduz(a|ir)?|aument(e|a|ar)|troc(a|ar)|troqu(e|em)|coloc(a|ar)|coloqu(e|em)|alter(e|a|ar|ou)|defin(a|e|ir)|sub(a|ir)|baix(e|a|ar)|diminu(a|i|ir))$`)
	// A ordem precisa falar do valor. "Atualiza a biblioteca dos webhooks" cita o assunto da regra e não manda mudar a regra.
	valueWords = regexp.MustCompile(`\b(regra|valor|limite|taxa|multa|juros|desconto|prazo|tolerancia|carencia|bonus|comissao|preco|tarifa|cota|maximo|minimo|percentual|nov[oa]s?|contrato|acordo|combina\w*|politica)\b`)
	codeWords  = regexp.MustCompile(`\b(bibliotecas?|versao|versoes|dependencias?|pacotes?|telas?|paginas?|pdf|layout|componentes?|modulos?|arquivos?|testes?|codigo|build|icones?|cor|cores|fonte|alinhamento|textos?|constantes?|nomes?|variave(l|is)|warnings?|refator\w*)\b`)
)

// Ordered atende a decisão de 31/12/2026: o usuário mandou mudar esta regra, sem dizer o número, e o código mostra a troca.
// Devolve o item com o pedido e a linha do código como prova. Mudança no código que o pedido não manda continua esperando.
func (it Item) Ordered(e Episode) (Item, bool) {
	original := it
	if (it.Op != "SUPERSEDE" && it.Op != "CONTRADICTS") || it.TargetRef == nil || it.Confidence < dictatedConfidence {
		return it, false
	}
	at := slices.IndexFunc(e.ActiveFacts, func(f ActiveFact) bool { return f.Ref == *it.TargetRef })
	request := collapse(e.UserRequest)
	if at < 0 || len([]rune(request)) < minQuote || len([]rune(request)) > maxQuote || strings.Contains(request, "[REDACTED:") {
		return it, false
	}
	target, plain := e.ActiveFacts[at], plainText(request)
	if hedgeWords.MatchString(plain) || codeWords.MatchString(plain) || !(valueWords.MatchString(plain) || swapWords.MatchString(plain)) || !orders(plain, stems(target.Title)) {
		return it, false
	}
	line, ok := changedLine(e.Diff, target.Title, it.Title)
	if !ok {
		line, _, ok = it.swappedLine(e)
		// O nome novo só está no código. O resto do título precisa vir da regra antiga ou do pedido.
		ok = ok && !missing(stems(it.Title), stems(target.Title+" "+target.Body+" "+request+" "+line))
	}
	if !ok {
		return it, false
	}
	it.Evidence, it.Commanded = []Evidence{{SourceRequest, request}, {SourceDiff, line}}, true
	known := withUnits(target.Title + " " + target.Body)
	maps.Copy(known, withUnits(line))
	maps.Copy(known, spokenNumbers(request))
	maps.Copy(known, withUnits(it.Title)) // a linha já provou pelo menos um; os outros são conferidos abaixo
	dated := it.withoutStart(e.OccurredAt)
	for n := range numberSet(dated.Title) {
		if !provenBy(n, it.Title, withUnits(line)) && !numberSet(target.Title + " " + target.Body)[n] && !spokenNumbers(request)[n] {
			return original, false
		}
	}
	for n := range numberSet(dated.Body) {
		if !known[n] {
			return original, false
		}
	}
	if !it.saidDate(request, e.OccurredAt) || !it.SameSubject(target.Title) ||
		!sameLimits(request, it.Title, it.Body, target.Title+" "+target.Body) {
		return original, false
	}
	return it, true
}

// orders procura uma ordem perto de uma palavra do assunto: depois do verbo ou, em "a multa mudou", antes dele.
func orders(plain string, subject map[string]bool) bool {
	words := strings.Fields(wordSeparator.ReplaceAllString(plain, " "))
	for i, w := range words {
		if !orderWords.MatchString(w) || (i > 0 && (words[i-1] == "nao" || words[i-1] == "sem")) {
			continue
		}
		for _, near := range words[max(0, i-orderReach):min(len(words), i+orderReach+1)] {
			if len([]rune(near)) >= minWord && subject[stem(near)] {
				return true
			}
		}
	}
	return false
}

// changedLine acha a única linha em que só o número mudou, do valor antigo para o novo.
func changedLine(diff, oldTitle, newTitle string) (string, bool) {
	before, after := withUnits(oldTitle), withUnits(newTitle)
	var found []string
	removed := map[string][]string{}
	previous := ""
	for raw := range strings.Lines(diff) {
		if len(raw) < 2 {
			continue
		}
		line := strings.TrimSpace(raw[1:])
		skeleton := numbers.ReplaceAllString(line, "#")
		switch {
		case strings.HasPrefix(raw, "--- ") || strings.HasPrefix(raw, "@@"):
			clear(removed)
		case strings.HasPrefix(raw, "+++ ") && strings.HasPrefix(previous, "--- "):
		case raw[0] == '-':
			removed[skeleton] = append(removed[skeleton], line)
		case raw[0] == '+':
			for _, old := range removed[skeleton] {
				if switched(old, line, before, after) {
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

func switched(old, line string, before, after map[string]bool) bool {
	was, now := numbers.FindAllString(old, -1), numbers.FindAllString(line, -1)
	changed := false
	for i := range min(len(was), len(now)) {
		a, b := plainNumber(was[i]), plainNumber(now[i])
		if a == b {
			continue
		}
		if !before[a] || !after[b] {
			return false // outro número da mesma linha também mudou
		}
		changed = true
	}
	return changed
}

// provenBy aceita o número do título na unidade em que o código o guarda: "4 segundos" e 4000.
func provenBy(n, title string, line map[string]bool) bool {
	if line[n] {
		return true
	}
	for _, m := range withUnit.FindAllString(strings.ToLower(title), -1) {
		if numberSet(m)[n] {
			for v := range withUnits(m) {
				if line[v] {
					return true
				}
			}
		}
	}
	return false
}
