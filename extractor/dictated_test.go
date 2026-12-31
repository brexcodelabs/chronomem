package extractor

import (
	"strings"
	"testing"
)

func TestDictated(t *testing.T) {
	ref := 7
	fact := ActiveFact{Ref: ref, TopicKey: "a.b"}
	for name, c := range map[string]struct {
		op, title, body, said, source, old string
		confidence                         float64
		want                               bool
	}{
		"regra nova":                   {"ADD", "Orçamento vale por 15 dias", "O orçamento vale por 15 dias.", "orçamento vale por 15 dias", SourceRequest, "", 0.9, true},
		"troca ditada":                 {"SUPERSEDE", "Limite diário do ouro de R$ 35.000", "Bronze 1000, prata 5000, ouro 35000.", "cliente ouro agora transfere até 35000 por dia", SourceRequest, "Limite diário do ouro de R$ 20.000 bronze 1000, prata 5000, ouro 20000", 0.95, true},
		"troca sem número":             {"SUPERSEDE", "Auditoria grava no ClickHouse", "A auditoria grava no ClickHouse.", "a auditoria vai para o ClickHouse, que custa menos", SourceRequest, "Auditoria grava no Cassandra", 0.9, true},
		"número só no código":          {"SUPERSEDE", "Orçamento vale por 20 dias", "Vale por 20 dias.", "corrige o alinhamento do pdf do orçamento", SourceRequest, "Orçamento vale por 15 dias", 0.9, false},
		"citação do valor antigo":      {"SUPERSEDE", "Curso parcelado em até 18 vezes", "Até 18 vezes.", "tem um aluno antigo com contrato de 10 vezes", SourceRequest, "Curso parcelado em até 10 vezes", 0.9, false},
		"número inventado no corpo":    {"ADD", "Orçamento vale por 15 dias", "Vale por 15 dias, com multa de 2%.", "orçamento vale por 15 dias", SourceRequest, "", 0.9, false},
		"prova só no diff":             {"ADD", "Orçamento vale por 15 dias", "Vale por 15 dias.", "orçamento vale por 15 dias", SourceDiff, "", 0.9, false},
		"pergunta":                     {"ADD", "Orçamento vale por 15 dias", "Vale por 15 dias.", "o orçamento vale por 15 dias?", SourceRequest, "", 0.9, false},
		"troca chamada de contradição": {"CONTRADICTS", "Pedidos até as 16h saem no mesmo dia", "Pedidos até as 16h saem no mesmo dia.", "o corte para sair no mesmo dia passou para as 16h", SourceRequest, "Pedidos até as 14h saem no mesmo dia", 0.9, true},
		"só um dos valores":            {"CONTRADICTS", "Comissão por loja: Curitiba 9%", "São Paulo 4%, Curitiba 9% e Recife 7%.", "a loja de Curitiba passa a receber 9% de comissão", SourceRequest, "Comissão por loja: São Paulo 4%, Curitiba 6%, Recife 7%", 0.8, true},
		"título igual":                 {"SUPERSEDE", "Limite diário por nível de conta", "Bronze R$ 1.000, prata R$ 5.000, ouro R$ 35.000.", "cliente ouro agora transfere até 35000 por dia", SourceRequest, "Limite diário por nível de conta: bronze R$ 1.000, prata R$ 5.000, ouro R$ 20.000", 0.9, true},
		"outra regra no mesmo arquivo": {"SUPERSEDE", "Reposição de câmera abaixo de 18 unidades", "Repõe abaixo de 18 unidades.", "o estoque de câmera agora dispara reposição abaixo de 18 unidades", SourceRequest, "Pedido mínimo de câmera de 10 unidades", 0.9, false},
		"valor antigo citado":          {"CONTRADICTS", "Alerta acima de 8 graus", "Alerta acima de 8 graus.", "o relatório de 2025 mostra o alerta acima de 8 graus", SourceRequest, "Alerta acima de 5 graus", 0.9, false},
		"palpite":                      {"SUPERSEDE", "Alerta acima de 8 graus", "Alerta acima de 8 graus.", "acho que o alerta agora é acima de 8 graus", SourceRequest, "Alerta acima de 5 graus", 0.9, false},
		"modelo em dúvida":             {"ADD", "Orçamento vale por 15 dias", "Vale por 15 dias.", "orçamento vale por 15 dias", SourceRequest, "", 0.6, false},
		"contradição":                  {"CONTRADICTS", "Orçamento vale por 20 dias", "Vale por 20 dias.", "orçamento de 20 dias", SourceRequest, "Orçamento vale por 15 dias", 0.9, false},
		"assunto sem relação":          {"ADD", "Senha expira em 15 dias", "A senha expira em 15 dias.", "arruma o botão da tela 15", SourceRequest, "", 0.9, false},
		"por cento em decimal":         {"ADD", "Multa de 7% no atraso", "Multa de 7% no atraso (TAXA = 0.07).", "a multa no atraso é de 7%", SourceRequest, "", 0.9, true},
		"decimal de outra taxa":        {"ADD", "Multa de 7% no atraso", "Multa de 7% no atraso (TAXA = 0.08).", "a multa no atraso é de 7%", SourceRequest, "", 0.9, false},
		"segundos em ms":               {"ADD", "Timeout de 10 segundos", "Timeout de 10 segundos (10000 ms).", "o timeout é de 10 segundos", SourceRequest, "", 0.9, true},
		"mil por extenso":              {"ADD", "Limite diário de R$ 20.000", "Limite diário de R$ 20.000.", "o limite diário é de 20 mil", SourceRequest, "", 0.9, true},
		"decimal com zero no fim":      {"ADD", "Gorjeta sugerida de 10%", "Gorjeta de 10% (GORJETA = 0.10).", "a gorjeta sugerida é de 10%", SourceRequest, "", 0.9, true},
		"mesmo prazo de outro produto": {"SUPERSEDE", "Devolução de contrabaixo em até 25 dias", "Até 25 dias.", "a devolução de contrabaixo é aceita até 25 dias depois da compra", SourceRequest, "Devolução de violão em até 25 dias", 0.9, false},
	} {
		it := Item{Op: c.op, Title: c.title, Body: c.body, Confidence: c.confidence, Evidence: []Evidence{{Source: c.source, Quote: c.said}}}
		e := Episode{UserRequest: c.said}
		if c.old != "" {
			fact.Title = c.old
			e.ActiveFacts, it.TargetRef = []ActiveFact{fact}, &ref
		}
		if got := it.Dictated(e); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
	for said, want := range map[string]bool{"o prazo é de 15 dias": true, "o prazo agora é de 15 dias": false} {
		doubtful := Item{Op: "ADD", Doubtful: true, Title: "Prazo de 15 dias", Body: "Prazo de 15 dias.", Confidence: 0.9, Evidence: []Evidence{{SourceRequest, said}}}
		if got := doubtful.Dictated(Episode{}); got != want {
			t.Errorf("alvo que não existe, %q: %v", said, got)
		}
	}
}

func TestDictatedMayCiteNeighbour(t *testing.T) {
	said := "o estoque de câmera dispara reposição abaixo de 18 unidades"
	it := Item{Op: "ADD", Title: "Reposição de câmera abaixo de 18 unidades", Body: "Repõe abaixo de 18 unidades, separada do pedido mínimo de 10 unidades.",
		Confidence: 0.9, Evidence: []Evidence{{SourceRequest, said}}}
	if it.Dictated(Episode{ActiveFacts: []ActiveFact{{Ref: 1, Title: "Devolução de suco em até 10 dias"}}}) {
		t.Error("aceitou número de uma regra sem relação")
	}
	near := Episode{ActiveFacts: []ActiveFact{{Ref: 1, Title: "Pedido mínimo de câmera de 10 unidades"}}}
	if !it.Dictated(near) {
		t.Error("reteve por citar a regra vizinha")
	}
	it.Title = "Reposição de câmera abaixo de 10 unidades"
	if it.Dictated(near) {
		t.Error("o título trouxe o valor da vizinha")
	}
}

// O modelo às vezes devolve o fato certo com a lista de provas vazia; sem isto, a mudança sumia e o valor antigo seguia valendo.
func TestVerifyFindsMissingProof(t *testing.T) {
	change := Item{Op: "CONTRADICTS", Kind: "BUSINESS_RULE", TopicKey: "saque.minimo", Scope: "project", Title: "Saque mínimo de R$ 40", Body: "Saque a partir de R$ 40.", Confidence: 0.7}
	diff := "--- a/src/saque.ts\n+++ b/src/saque.ts\n@@ -1 +1 @@\n-const SAQUE_MINIMO = 25\n+const SAQUE_MINIMO = 40\n"
	for name, c := range map[string]struct {
		e    Episode
		want string
	}{
		"no código": {Episode{UserRequest: "refatora o saque", Diff: diff}, SourceDiff + ":const SAQUE_MINIMO = 40"},
		"no pedido": {Episode{UserRequest: "o saque mínimo é 40 reais", Diff: diff}, SourceRequest + ":o saque mínimo é 40 reais"},
		"em nenhum": {Episode{UserRequest: "refatora o saque", Diff: strings.ReplaceAll(diff, "40", "45")}, ""},
	} {
		kept, _ := Verify(Extraction{Items: []Item{change}}, c.e)
		got := ""
		if len(kept) == 1 {
			got = kept[0].Evidence[0].Source + ":" + kept[0].Evidence[0].Quote
		}
		if got != c.want {
			t.Errorf("%s: %q", name, got)
		}
	}
}
