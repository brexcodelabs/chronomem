package extractor

import (
	_ "embed"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/brexcodelabs/chronomem/internal/llm"
)

// Turno menor que isto só ajusta o que existe. A leitura das regras já cobre a mudança de valor e a lição de um conserto curto.
const minBuiltLines = 10

// BuiltPrompt é a instrução da segunda leitura. Pedir regra e inventário juntos fazia o modelo devolver só as regras.
//
//go:embed built.md
var BuiltPrompt string

// Builds diz se o turno mudou código o bastante para valer a segunda leitura.
func (e Episode) Builds() bool {
	added := 0
	for line := range strings.Lines(e.Diff) {
		if strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++ ") && strings.TrimSpace(line[1:]) != "" {
			added++
		}
	}
	return added >= minBuiltLines
}

// changesOld diz se o turno mexeu em linha que já existia. Sem isso não houve conserto.
func (e Episode) changesOld() bool {
	for line := range strings.Lines(e.Diff) {
		header := strings.HasPrefix(line, "--- ") // "--- a/x" abre um arquivo; uma linha removida que começa com "-- " é rara e só custa a lição
		if strings.HasPrefix(line, "-") && !header && strings.TrimSpace(line[1:]) != "" {
			return true
		}
	}
	return false
}

// BuiltRequest pede o que foi construído. O episódio precisa ter passado por Record.
func BuiltRequest(models []string, e Episode) (llm.Request, error) {
	request, err := Request(models, e)
	request.System = BuiltPrompt
	// Só esta leitura usa os dois blocos: na das regras, eles são texto a mais sem regra dentro.
	request.User += promptBlock("arquivos_alterados", strings.Join(e.ChangedFiles, "\n")) +
		promptBlock("registrado_neste_turno", strings.Join(e.Recorded, "\n"))
	return request, err
}

// Record devolve o episódio com o que a leitura das regras já tirou dele.
func (e Episode) Record(items []Item) Episode {
	for _, it := range items {
		e.Recorded = append(e.Recorded, it.TopicKey+" | "+it.Title+" | "+it.Body)
		if it.Kind == "BUSINESS_RULE" {
			e.Rules = append(e.Rules, it.Title)
		}
	}
	return e
}

// VerifyBuilt confere a segunda leitura. Só fica o que o código mostra: a palavra do usuário sai da prova, senão um resumo do modelo
// entraria como regra ditada.
func VerifyBuilt(raw Extraction, e Episode) (kept []Item, dropped []error) {
	checked, dropped := Verify(raw, e)
	rules := e.ruleNumbers()
	for _, it := range checked {
		it.Body = withoutRuleValues(it.Body, rules)
		it.Evidence = slices.DeleteFunc(it.Evidence, func(ev Evidence) bool { return ev.Source != SourceDiff })
		switch {
		case it.Kind == "BUSINESS_RULE":
			dropped = append(dropped, fmt.Errorf("construção: %q é regra de negócio", it.Title))
		case it.Kind == "BUGFIX_LESSON" && !e.changesOld():
			dropped = append(dropped, fmt.Errorf("construção: %q é lição de um erro que nunca existiu, o turno só criou código", it.Title))
		case it.Body == "":
			dropped = append(dropped, fmt.Errorf("construção: %q só repete valor de regra", it.Title))
		case it.Doubtful:
			dropped = append(dropped, fmt.Errorf("construção: %q troca um item que não existe", it.Title))
		case it.TargetRef != nil && slices.ContainsFunc(e.ActiveFacts, func(f ActiveFact) bool { return f.Ref == *it.TargetRef && f.Kind == "BUSINESS_RULE" }):
			dropped = append(dropped, fmt.Errorf("construção: %q aponta para uma regra de negócio", it.Title))
		case len(it.Evidence) == 0 || it.Unquoted:
			dropped = append(dropped, fmt.Errorf("construção: %q sem trecho do código", it.Title))
		default:
			kept = append(kept, it)
		}
	}
	return kept, dropped
}

// ruleNumbers junta os números das regras que já valem e das que saíram deste turno.
func (e Episode) ruleNumbers() map[string]bool {
	out := map[string]bool{}
	for _, f := range e.ActiveFacts {
		if f.Kind == "BUSINESS_RULE" {
			maps.Copy(out, numberSet(f.Title))
		}
	}
	for _, r := range e.Rules {
		maps.Copy(out, numberSet(r))
	}
	return out
}

// withoutRuleValues tira as frases que repetem o valor de uma regra: quando ela mudasse, o inventário diria o valor velho.
func withoutRuleValues(body string, rules map[string]bool) string {
	var kept []string
	for _, sentence := range sentences(body) {
		if !shares(numberSet(sentence), rules) {
			kept = append(kept, sentence)
		}
	}
	return strings.Join(kept, " ")
}
