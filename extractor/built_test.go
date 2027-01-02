package extractor

import (
	"strings"
	"testing"
)

func TestTopicWithoutValue(t *testing.T) {
	for raw, want := range map[string]string{
		"interface.paginacao-20-itens": "interface.paginacao-itens", "locacao.desconto-sete-dias": "locacao.desconto-dias",
		"seguranca.oauth2": "seguranca.oauth2", "relatorio.2027": "relatorio.2027",
	} {
		if got := withoutValue(raw); got != want {
			t.Errorf("%s = %s, esperado %s", raw, got, want)
		}
	}
	e := Episode{UserRequest: "as listas mostram 50 itens por página", ExistingTopics: []string{"interface.paginacao-20-itens"}}
	it := Item{Op: "ADD", Kind: "BUSINESS_RULE", TopicKey: "interface.paginacao-20-itens", Title: "Listas com 50 itens", Body: "Listas com 50 itens.",
		Confidence: 0.9, Evidence: []Evidence{{SourceRequest, e.UserRequest}}}
	if got, err := it.verify(e); err != nil || got.TopicKey != "interface.paginacao-20-itens" {
		t.Errorf("a chave que já existe mudou: %q, %v", got.TopicKey, err)
	}
}

func TestDictatedRuleKeepsOnlyWhatWasSaid(t *testing.T) {
	for name, c := range map[string]struct{ said, title, body, want string }{
		"trecho depois da vírgula": {"As listas mostram 20 itens por página.", "Listas mostram 20 itens por página",
			"As listas mostram 20 itens por página, com controles de página anterior e próxima.", "As listas mostram 20 itens por página."},
		"frase seguinte": {"A multa por atraso é de 10% da diária por dia.", "Multa por atraso de 10% da diária",
			"A multa por atraso é de 10% da diária por dia. O cálculo arredonda o total uma vez.", "A multa por atraso é de 10% da diária por dia."},
		"exceção dita fica": {"Equipamento em manutenção aparece na lista, mas sem o botão Alugar.", "Equipamento em manutenção aparece sem o botão Alugar",
			"Equipamento em manutenção aparece na lista, mas sem o botão Alugar.", "Equipamento em manutenção aparece na lista, mas sem o botão Alugar."},
		"lista dita fica": {"O frete é grátis para Santos, Campinas e Sorocaba.", "Frete grátis para Santos, Campinas e Sorocaba",
			"O frete é grátis para Santos, Campinas e Sorocaba.", "O frete é grátis para Santos, Campinas e Sorocaba."},
		"teto dito de outro jeito": {"Regras: uma locação dura no máximo 30 dias. Cliente atrasado não aluga.", "Locação dura no máximo 30 dias",
			"Uma locação não pode ultrapassar 30 dias. Período acima disso é recusado.", "Uma locação não pode ultrapassar 30 dias."},
		"primeira frase recusada": {"Regras: uma locação dura no máximo 30 dias. Cliente atrasado não aluga.", "Locação dura no máximo 30 dias",
			"Locação nunca é renovada. Período acima de 30 dias é recusado.", "uma locação dura no máximo 30 dias."},
		"duas regras em um item": {"Guarde os dados em um arquivo JSON. Todo valor em dinheiro é guardado em centavos, como inteiro.", "Dados guardados em arquivo JSON",
			"Os dados ficam em um arquivo JSON. Valores em dinheiro são inteiros em centavos.", "Os dados ficam em um arquivo JSON. Valores em dinheiro são inteiros em centavos."},
	} {
		t.Run(name, func(t *testing.T) {
			it := Item{Op: "ADD", Kind: "BUSINESS_RULE", Title: c.title, Body: c.body, Confidence: 0.95, Evidence: []Evidence{{SourceRequest, strings.Split(strings.TrimPrefix(c.said, "Regras: "), ". ")[0]}}}
			if got, ok := it.Dictate(Episode{UserRequest: c.said}); !ok || got.Body != c.want {
				t.Errorf("valendo %v, corpo %q", ok, got.Body)
			}
		})
	}
}

func TestBuiltLeavesRuleValuesOut(t *testing.T) {
	const line = "mux.HandleFunc(\"POST /locacoes/{id}/cancelar\", cancelar)"
	e := Episode{Diff: "+" + line, UserRequest: "crie"}.Record([]Item{{Kind: "BUSINESS_RULE", TopicKey: "locacao.cancelamento", Title: "Cancelamento até 24 horas antes"}})
	item := Item{Op: "ADD", Kind: "FEATURE", TopicKey: "locacoes.api", Title: "Locações em /locacoes", Confidence: 0.8, Evidence: []Evidence{{SourceDiff, line}},
		Body: "Cancela em /locacoes/{id}/cancelar. Só até 24 horas antes da retirada."}
	only := item
	only.Body = "Só até 24 horas antes da retirada."
	lesson := item
	lesson.Kind, lesson.Body = "BUGFIX_LESSON", "Sintoma: duplicava. Causa: sem trava. Evite: gravar sem trava."
	kept, dropped := VerifyBuilt(Extraction{Items: []Item{item, only, lesson}}, e)
	if len(kept) != 1 || kept[0].Body != "Cancela em /locacoes/{id}/cancelar." || len(dropped) != 2 || !strings.Contains(dropped[0].Error(), "valor de regra") {
		t.Errorf("itens = %+v, recusas = %v", kept, dropped)
	}
}
