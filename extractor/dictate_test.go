package extractor

import (
	"testing"
	"time"
)

// O texto que o modelo acrescenta em volta da regra não decide se ela vale. O primeiro caso é o segundo teste real, de 31/12/2026.
func TestDictateDoesNotDependOnTheComment(t *testing.T) {
	const fine = "a partir de agora, a multa por atraso é de 2%"
	for name, c := range map[string]struct {
		request, title, body, old, oldBody string
		want                               bool
		wantTitle, wantBody                string
	}{
		"comentário com negação": {fine, "Multa por atraso de 2%", "A multa por atraso é de 2%. A regra foi informada pelo usuário no pedido, mas não há implementação no repositório até o momento.", "", "",
			true, "Multa por atraso de 2%", "A multa por atraso é de 2%."},
		"comentário na mesma frase": {fine, "Multa por atraso de 2%", "A multa por atraso é de 2%, ainda sem código que a aplique.", "", "",
			true, "Multa por atraso de 2%", fine},
		"comentário com número": {fine, "Multa por atraso de 2%", "A multa por atraso é de 2%. Busca em 14 arquivos.", "", "",
			true, "Multa por atraso de 2%", "A multa por atraso é de 2%."},
		"comentário no título": {fine, "Multa por atraso de 2% (não implementada)", "A multa por atraso é de 2%.", "", "", true, fine, fine},
		"valor trocado":        {fine, "Multa por atraso de 3%", "A multa por atraso é de 3%.", "", "", false, "", ""},
		"negação perdida": {"cliente novo não pode parcelar em 12 vezes", "Cliente novo parcela em 12 vezes", "Parcela em 12 vezes.", "", "",
			true, "cliente novo não pode parcelar em 12 vezes", "cliente novo não pode parcelar em 12 vezes"},
		"exceção perdida": {"todo cliente parcela em 12 vezes, exceto o novo", "Todo cliente parcela em 12 vezes", "Parcela em 12 vezes.", "", "",
			true, "todo cliente parcela em 12 vezes, exceto o novo", "todo cliente parcela em 12 vezes, exceto o novo"},
		"outro assunto": {"arruma o botão da tela 15", "Senha expira em 15 dias", "A senha expira em 15 dias.", "", "", false, "", ""},
		"pergunta":      {"a multa por atraso é de 2%?", "Multa por atraso de 2%", "A multa é de 2%.", "", "", false, "", ""},
		"troca com ruído": {"a multa por atraso agora é de 3%", "Multa por atraso de 3%", "A multa por atraso é de 3%. O código ainda não mudou.", "Multa por atraso de 2%", "A multa por atraso é de 2% (TAXA = 0.02).",
			true, "Multa por atraso de 3%", "A multa por atraso é de 3%."},
		"troca que apagaria os vizinhos": {"cliente ouro agora transfere até 35000 por dia", "Limite diário do ouro de R$ 35.000", "O ouro transfere até R$ 35.000. O código não mudou.",
			"Limite diário por nível", "Limite diário: bronze R$ 1.000, prata R$ 5.000, ouro R$ 20.000.", false, "", ""},
		"troca que apagaria a exceção": {"a multa por atraso agora é de 3%", "Multa por atraso de 3%", "A multa é de 3%. O código ainda está sem a mudança.",
			"Multa por atraso de 2%", "A multa por atraso é de 2%, exceto para aposentados.", false, "", ""},
	} {
		e := Episode{UserRequest: c.request, OccurredAt: time.Date(2026, 12, 31, 11, 16, 0, 0, time.Local)}
		it := Item{Op: "ADD", Title: c.title, Body: c.body, Confidence: 0.9, Evidence: []Evidence{{SourceRequest, c.request}}}
		if c.old != "" {
			ref := 4
			it.Op, it.TargetRef, e.ActiveFacts = "SUPERSEDE", &ref, []ActiveFact{{Ref: ref, TopicKey: "a.b", Title: c.old, Body: c.oldBody}}
		}
		got, ok := it.Dictate(e)
		if ok != c.want {
			t.Errorf("%s: vale na hora = %v", name, ok)
		}
		if ok && (got.Title != c.wantTitle || got.Body != c.wantBody) {
			t.Errorf("%s: %q / %q", name, got.Title, got.Body)
		}
	}
}

func TestOrderDoesNotDependOnTheComment(t *testing.T) {
	ref := 1
	it := Item{Op: "CONTRADICTS", TargetRef: &ref, Title: "Taxa de serviço de 7%", Body: "A taxa é de 7%. O contrato novo não foi encontrado em 12 arquivos.", Confidence: 0.8,
		Evidence: []Evidence{{SourceDiff, "const TAXA = 0.07"}}}
	e := Episode{UserRequest: "ajuste a taxa de serviço conforme o contrato novo", Diff: "--- a/r.ts\n+++ b/r.ts\n@@ -1 +1 @@\n-const TAXA = 0.05\n+const TAXA = 0.07\n",
		ActiveFacts: []ActiveFact{{Ref: 1, TopicKey: "a.b", Title: "Taxa de serviço de 5%", Body: "Taxa de serviço de 5%."}}}
	if got, ok := it.Order(e); !ok || got.Body != "Taxa de serviço de 7%." {
		t.Errorf("%v %q", ok, got.Body)
	}
}

func TestQuoteWithoutTheSubject(t *testing.T) {
	const said = "antecedência do check-in: voo nacional 1 hora, voo internacional 3 horas, voo fretado 2 horas"
	it := Item{Op: "ADD", Title: "Antecedência de check-in por tipo de voo", Confidence: 0.6, Evidence: []Evidence{{SourceRequest, "voo nacional 1 hora, voo internacional 3 horas, voo fretado 2 horas"}},
		Body: "O check-in abre com antecedência de 1 hora para voo nacional, 3 horas para voo internacional e 2 horas para voo fretado."}
	if _, ok := it.Dictate(Episode{UserRequest: said}); !ok {
		t.Error("a citação deixou o assunto fora, mas a frase do pedido o traz")
	}
}
