package extractor

import "testing"

func TestDictated(t *testing.T) {
	ref := 7
	fact := ActiveFact{Ref: ref, TopicKey: "a.b"}
	for name, c := range map[string]struct {
		op, title, body, said, source, old string
		confidence                         float64
		want                               bool
	}{
		"regra nova":                {"ADD", "Orçamento vale por 15 dias", "O orçamento vale por 15 dias.", "orçamento vale por 15 dias", SourceRequest, "", 0.9, true},
		"troca ditada":              {"SUPERSEDE", "Limite diário do ouro de R$ 35.000", "Bronze 1000, prata 5000, ouro 35000.", "cliente ouro agora transfere até 35000 por dia", SourceRequest, "Limite diário do ouro de R$ 20.000 bronze 1000, prata 5000, ouro 20000", 0.95, true},
		"troca sem número":          {"SUPERSEDE", "Auditoria grava no ClickHouse", "A auditoria grava no ClickHouse.", "a auditoria vai para o ClickHouse, que custa menos", SourceRequest, "Auditoria grava no Cassandra", 0.9, true},
		"número só no código":       {"SUPERSEDE", "Orçamento vale por 20 dias", "Vale por 20 dias.", "corrige o alinhamento do pdf do orçamento", SourceRequest, "Orçamento vale por 15 dias", 0.9, false},
		"citação do valor antigo":   {"SUPERSEDE", "Curso parcelado em até 18 vezes", "Até 18 vezes.", "tem um aluno antigo com contrato de 10 vezes", SourceRequest, "Curso parcelado em até 10 vezes", 0.9, false},
		"número inventado no corpo": {"ADD", "Orçamento vale por 15 dias", "Vale por 15 dias, com multa de 2%.", "orçamento vale por 15 dias", SourceRequest, "", 0.9, false},
		"prova só no diff":          {"ADD", "Orçamento vale por 15 dias", "Vale por 15 dias.", "orçamento vale por 15 dias", SourceDiff, "", 0.9, false},
		"pergunta":                  {"ADD", "Orçamento vale por 15 dias", "Vale por 15 dias.", "o orçamento vale por 15 dias?", SourceRequest, "", 0.9, false},
		"modelo em dúvida":          {"ADD", "Orçamento vale por 15 dias", "Vale por 15 dias.", "orçamento vale por 15 dias", SourceRequest, "", 0.8, false},
		"contradição":               {"CONTRADICTS", "Orçamento vale por 20 dias", "Vale por 20 dias.", "orçamento de 20 dias", SourceRequest, "Orçamento vale por 15 dias", 0.9, false},
		"assunto sem relação":       {"ADD", "Senha expira em 15 dias", "A senha expira em 15 dias.", "arruma o botão da tela 15", SourceRequest, "", 0.9, false},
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
	doubtful := Item{Op: "ADD", Doubtful: true, Title: "Prazo de 15 dias", Body: "Prazo de 15 dias.", Confidence: 0.9, Evidence: []Evidence{{SourceRequest, "prazo de 15 dias"}}}
	if doubtful.Dictated(Episode{}) {
		t.Error("alvo inventado entrou sozinho")
	}
}
