package extractor

import (
	"regexp"
	"slices"
)

var limitWord = regexp.MustCompile(`^(acima|abaixo|partir|maxim[oa]|minim[oa]|mais|menos|maior|menor|desde|apos|antes|depois|somente|apenas)$`)

// checkConfirm só aceita a confirmação que repete o fato. O modelo já confirmou "2 dias" citando "por 5 dias", e a mudança sumiu
// sem deixar nada para a pessoa ver.
func (it Item) checkConfirm(e Episode) Item {
	if it.Op != "CONFIRM" {
		return it
	}
	at := slices.IndexFunc(e.ActiveFacts, func(f ActiveFact) bool { return f.Ref == *it.TargetRef })
	target, said := e.ActiveFacts[at], it.said()
	known := withUnits(target.Title + " " + target.Body)
	otherTitle := missing(numberSet(it.Title), known)
	otherQuote := missing(numberSet(said), known) && !shares(spokenNumbers(said), known)
	if otherTitle || otherQuote {
		if !otherTitle {
			it.useQuote(said) // o título ainda traz o valor antigo
		}
		if it.SameSubject(target.Title) {
			it.Op = "CONTRADICTS"
		} else {
			it.Op, it.TargetRef = "ADD", nil
		}
		return it
	}
	if said == "" {
		return it
	}
	// Mesmo número, mas outra coisa: "devolução de serra" não confirma "devolução de nível". Uma frase reescrita também cai aqui, e a
	// pessoa resolve com um clique; confirmar por engano perderia a regra nova.
	words := stems(target.Title + " " + target.Body)
	if missing(withoutNumbers(stems(target.Title)), stems(said)) && missing(withoutNumbers(stems(said)), words) {
		if collapse(plainText(it.Title)) == collapse(plainText(target.Title)) {
			it.useQuote(said)
		}
		it.Op, it.TargetRef, it.Doubtful, it.Unquoted = "ADD", nil, true, true
	}
	return it
}

// useQuote põe as palavras do usuário no lugar do texto que o modelo copiou do fato antigo.
func (it *Item) useQuote(said string) {
	text := []rune(collapse(said))
	it.Title, it.Body = string(text[:min(len(text), maxTitle)]), string(text)
}

func missing(words, known map[string]bool) bool {
	for w := range words {
		if !known[w] {
			return true
		}
	}
	return false
}

func shares(a, b map[string]bool) bool {
	for w := range a {
		if b[w] {
			return true
		}
	}
	return false
}

func withoutNumbers(words map[string]bool) map[string]bool {
	out := map[string]bool{}
	for w := range words {
		if _, spelled := units[w]; !spelled && !numbers.MatchString(w) {
			out[w] = true
		}
	}
	return out
}

// ownTopic separa a regra nova que o modelo pôs no assunto de outra. Um assunto guarda um valor só: aprovar a devolução de
// pandeiro encerrava a de flauta. Com o assunto parecido, a pessoa ainda pode dizer que é o mesmo. Se o pedido fala em mudança, ou
// se só o código mudou, a proposta continua ligada ao valor antigo.
func (it Item) ownTopic(e Episode) Item {
	said := it.said()
	if it.Op == "CONFIRM" || said == "" || (it.Op == "ADD" && !it.SingleValue) || changeWords.MatchString(plainText(said)) {
		return it
	}
	at := slices.IndexFunc(e.ActiveFacts, func(f ActiveFact) bool {
		if it.TargetRef != nil {
			return f.Ref == *it.TargetRef
		}
		return f.TopicKey == it.TopicKey
	})
	if at < 0 || it.SameSubject(e.ActiveFacts[at].Title) {
		return it
	}
	old := e.ActiveFacts[at]
	known := stems(old.Title)
	for _, word := range wordSeparator.Split(plainText(it.Title), -1) {
		if fresh := withoutNumbers(stems(word)); len(fresh) == 0 || !missing(fresh, known) || limitWord.MatchString(word) {
			continue
		}
		if key := cleanTopic(old.TopicKey + "-" + word); topicFormat.MatchString(key) {
			it.TopicKey = key
			it.Op, it.TargetRef, it.Doubtful, it.Unquoted = "ADD", nil, true, true
			return it
		}
	}
	return it // nenhuma palavra diz que é outra coisa: "acima de 100" e "a partir de 100" são a mesma regra
}
