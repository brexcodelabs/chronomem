package extractor

import (
	_ "embed"
	"fmt"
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

// BuiltRequest pede o que foi construído. recorded são os itens que a leitura das regras já tirou deste turno.
func BuiltRequest(models []string, e Episode, recorded []Item) (llm.Request, error) {
	for _, it := range recorded {
		e.Recorded = append(e.Recorded, it.TopicKey+" | "+it.Title+" | "+it.Body)
	}
	request, err := Request(models, e)
	request.System = BuiltPrompt
	return request, err
}

// VerifyBuilt confere a segunda leitura. Só fica o que o código mostra: a palavra do usuário sai da prova, senão um resumo do modelo
// entraria como regra ditada.
func VerifyBuilt(raw Extraction, e Episode) (kept []Item, dropped []error) {
	checked, dropped := Verify(raw, e)
	for _, it := range checked {
		it.Evidence = slices.DeleteFunc(it.Evidence, func(ev Evidence) bool { return ev.Source != SourceDiff })
		switch {
		case it.Kind == "BUSINESS_RULE":
			dropped = append(dropped, fmt.Errorf("construção: %q é regra de negócio", it.Title))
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
