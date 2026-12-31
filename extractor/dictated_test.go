package extractor

import (
	"strings"
	"testing"
	"time"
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
		"modelo em dúvida":             {"ADD", "Orçamento vale por 15 dias", "Vale por 15 dias.", "orçamento vale por 15 dias", SourceRequest, "", 0.55, false},
		"contradição":                  {"CONTRADICTS", "Orçamento vale por 20 dias", "Vale por 20 dias.", "orçamento de 20 dias", SourceRequest, "Orçamento vale por 15 dias", 0.9, false},
		"assunto sem relação":          {"ADD", "Senha expira em 15 dias", "A senha expira em 15 dias.", "arruma o botão da tela 15", SourceRequest, "", 0.9, false},
		"por cento em decimal":         {"ADD", "Multa de 7% no atraso", "Multa de 7% no atraso (TAXA = 0.07).", "a multa no atraso é de 7%", SourceRequest, "", 0.9, true},
		"decimal de outra taxa":        {"ADD", "Multa de 7% no atraso", "Multa de 7% no atraso (TAXA = 0.08).", "a multa no atraso é de 7%", SourceRequest, "", 0.9, false},
		"segundos em ms":               {"ADD", "Timeout de 10 segundos", "Timeout de 10 segundos (10000 ms).", "o timeout é de 10 segundos", SourceRequest, "", 0.9, true},
		"mil por extenso":              {"ADD", "Limite diário de R$ 20.000", "Limite diário de R$ 20.000.", "o limite diário é de 20 mil", SourceRequest, "", 0.9, true},
		"decimal com zero no fim":      {"ADD", "Gorjeta sugerida de 10%", "Gorjeta de 10% (GORJETA = 0.10).", "a gorjeta sugerida é de 10%", SourceRequest, "", 0.9, true},
		"libera sem dizer que mudou":   {"CONTRADICTS", "Tutor leva no máximo 3 animais por consulta", "Até 3 animais por consulta.", "libera 3 animais por consulta", SourceRequest, "Tutor leva no máximo 2 animais por consulta", 0.8, true},
		"nome trocado por outro":       {"SUPERSEDE", "Catálogo usa PostgreSQL como banco de dados", "O catálogo usa PostgreSQL.", "vamos trocar o banco do catálogo: agora usa PostgreSQL", SourceRequest, "Serviço de catálogo usa MongoDB", 0.9, true},
		"nome novo sem falar em troca": {"SUPERSEDE", "Cache do catálogo usa Redis", "O cache do catálogo usa Redis.", "o cache do catálogo agora usa Redis", SourceRequest, "Serviço de catálogo usa MongoDB", 0.9, false},
		"número por extenso":           {"SUPERSEDE", "Relatório de estoque roda a cada 1 hora", "Roda a cada 1 hora.", "o relatório de estoque agora roda uma vez por hora", SourceRequest, "Relatório de estoque roda a cada 6 horas", 0.9, true},
		"número composto por extenso":  {"SUPERSEDE", "Relatório de estoque roda a cada 5 horas", "Roda a cada 5 horas.", "o relatório de estoque agora roda a cada vinte e cinco horas", SourceRequest, "Relatório de estoque roda a cada 6 horas", 0.9, false},
		"hora no singular":             {"SUPERSEDE", "Chamado crítico com resposta em 1 hora", "Resposta em 1 hora.", "o contrato novo exige: chamado crítico tem resposta em 1 hora", SourceRequest, "Chamado crítico precisa de resposta em 2 horas", 0.9, true},
		"nome de três letras":          {"SUPERSEDE", "Validação da API usa Zod", "A validação da API usa Zod.", "decisão final: a validação da api usa zod", SourceRequest, "Validação da API usa Yup", 0.9, true},
		"nome curto não dito":          {"SUPERSEDE", "Validação da API usa Zod", "A validação da API usa Zod.", "arruma a validação da api", SourceRequest, "Validação da API usa Yup", 0.9, false},
		"volta ao que era":             {"SUPERSEDE", "Só administrador pode excluir cliente", "Somente administrador contém a permissão de excluir.", "deu problema: volta a regra, só o administrador pode excluir cliente", SourceRequest, "Administrador e atendente podem excluir cliente", 0.9, true},
		"como era antes":               {"SUPERSEDE", "Só administrador exclui cliente", "Somente usuários com perfil administrador podem excluir um cliente. Os demais perfis, inclusive atendente, não têm essa permissão.", "deu problema: só o administrador pode excluir cliente, como era antes", SourceRequest, "Administrador e atendente podem excluir cliente", 0.9, true},
		"ninguém mais":                 {"CONTRADICTS", "Pedido mínimo de R$ 60", "O valor mínimo de um pedido é de R$ 60.", "ninguém mais fecha pedido abaixo de 60 reais", SourceRequest, "Pedido mínimo de R$ 40", 0.8, true},
		"mover":                        {"SUPERSEDE", "Imagens de produtos no Google Cloud Storage", "As imagens dos produtos ficam no Google Cloud Storage.", "vamos mover as imagens dos produtos para o Google Cloud Storage", SourceRequest, "Imagens de produtos ficam no S3", 0.8, true},
		"desfaça":                      {"CONTRADICTS", "Pedido espera pagamento por 5 dias", "Espera 5 dias.", "desfaça a mudança: o pedido espera o pagamento por 5 dias, como antes", SourceRequest, "Pedido espera pagamento por 2 dias", 0.8, true},
		"data de hoje no corpo":        {"ADD", "Multa por atraso de 2%", "A multa por atraso é de 2%. O valor passa a valer a partir de 31/12/2026.", "a partir de agora, a multa por atraso é de 2%", SourceRequest, "", 0.9, true},
		"data inventada no corpo":      {"ADD", "Multa por atraso de 2%", "A multa por atraso é de 2%, desde 30/11/2026.", "a partir de agora, a multa por atraso é de 2%", SourceRequest, "", 0.9, false},
		"cai para":                     {"CONTRADICTS", "Retenção de 10% da entrada na desistência", "Retenção de 10%.", "a retenção da entrada na desistência cai para 10%", SourceRequest, "Retenção de 20% da entrada na desistência do comprador", 0.9, true},
		"cai sem mudança":              {"CONTRADICTS", "Conexão refeita 3 vezes", "Refaz 3 vezes.", "quando a conexão cai refaz 3 vezes", SourceRequest, "Conexão refeita 5 vezes", 0.9, false},
		"alguém pediu":                 {"CONTRADICTS", "Professor lança faltas até 4 dias após a aula", "Até 4 dias.", "a secretaria pediu 4 dias depois da aula", SourceRequest, "Professor lança faltas até 7 dias após a aula", 0.8, true},
		"produto de três letras":       {"SUPERSEDE", "Reposição de mel abaixo de 9 unidades", "Abaixo de 9 unidades.", "a reposição de mel é abaixo de 9 unidades", SourceRequest, "Reposição de iogurte abaixo de 5 unidades", 0.9, false},
		"mesmo prazo de outro produto": {"SUPERSEDE", "Devolução de contrabaixo em até 25 dias", "Até 25 dias.", "a devolução de contrabaixo é aceita até 25 dias depois da compra", SourceRequest, "Devolução de violão em até 25 dias", 0.9, false},
	} {
		it := Item{Op: c.op, Title: c.title, Body: c.body, Confidence: c.confidence, Evidence: []Evidence{{Source: c.source, Quote: c.said}}}
		e := Episode{UserRequest: c.said, OccurredAt: time.Date(2026, 12, 31, 10, 33, 0, 0, time.Local)}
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
		if got := doubtful.Dictated(Episode{ActiveFacts: []ActiveFact{{Ref: 3, Title: "Entrega em 9 dias", Body: "Entrega em 9 dias."}}}); got != want {
			t.Errorf("alvo que não existe, %q: %v", said, got)
		}
		if !doubtful.Dictated(Episode{}) {
			t.Errorf("com a memória vazia não há valor antigo a trocar: %q", said)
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

// A negação, a exceção ou o "só" do pedido precisam aparecer na regra, e a regra não pode inventar um deles.
func TestDictatedKeepsTheLimits(t *testing.T) {
	for name, c := range map[string]struct {
		request, quote, title, body string
		want                        bool
	}{
		"negação perdida":          {"cliente novo não pode parcelar em 12 vezes", "cliente novo não pode parcelar em 12 vezes", "Cliente novo parcela em 12 vezes", "Parcela em 12 vezes.", false},
		"negação fora da citação":  {"cliente novo não pode parcelar em 12 vezes", "pode parcelar em 12 vezes", "Cliente novo parcela em 12 vezes", "Parcela em 12 vezes.", false},
		"negação mantida":          {"cliente novo não pode parcelar em 12 vezes", "cliente novo não pode parcelar em 12 vezes", "Cliente novo não parcela em 12 vezes", "Proibido parcelar em 12 vezes.", true},
		"negação inventada":        {"cliente novo parcela em 12 vezes", "cliente novo parcela em 12 vezes", "Cliente novo não parcela em 12 vezes", "Sem parcelar em 12 vezes.", false},
		"exceção perdida":          {"todo cliente parcela em 12 vezes, exceto o novo", "todo cliente parcela em 12 vezes", "Todo cliente parcela em 12 vezes", "Parcela em 12 vezes.", false},
		"restrição perdida":        {"só cliente ouro parcela em 12 vezes", "cliente ouro parcela em 12 vezes", "Cliente ouro parcela em 12 vezes", "Parcela em 12 vezes.", false},
		"restrição em outra forma": {"só cliente ouro parcela em 12 vezes", "só cliente ouro parcela em 12 vezes", "Parcela em 12 vezes exclusiva do cliente ouro", "Parcela em 12 vezes.", true},
		"só a partir de":           {"frete grátis agora só a partir de 350 reais", "frete grátis agora só a partir de 350 reais", "Frete grátis a partir de R$ 350", "Frete grátis a partir de R$ 350.", true},
		"valor antigo negado":      {"a multa é de 5%, não 2%", "a multa é de 5%, não 2%", "Multa de 5%", "Multa de 5%.", true},
		"motivo com negação":       {"a auditoria não deixou: o código volta a valer 60 segundos", "o código volta a valer 60 segundos", "Código válido por 60 segundos", "Código válido por 60 segundos.", true},
		"só em outra posição":      {"encerra a conta só depois de 400 dias sem acesso", "encerra a conta só depois de 400 dias sem acesso", "Conta encerrada após 400 dias sem acesso", "A conta só é encerrada após 400 dias sem acesso.", true},
		"negação antes de vírgula": {"quem não pagou parcela em 12 vezes", "parcela em 12 vezes", "Parcela em 12 vezes", "Parcela em 12 vezes.", false},
		"só diz que outros não":    {"só cliente ouro parcela em 12 vezes", "só cliente ouro parcela em 12 vezes", "Só cliente ouro parcela em 12 vezes", "Os outros clientes não parcelam em 12 vezes.", true},
		"negação em outra frase":   {"não mexe no layout. a multa é de 5%", "a multa é de 5%", "Multa de 5%", "Multa de 5%.", true},
		"negação em outra linha":   {"- não mexe no layout\n- a multa é de 5%", "a multa é de 5%", "Multa de 5%", "Multa de 5%.", true},
	} {
		it := Item{Op: "ADD", Title: c.title, Body: c.body, Confidence: 0.9, Evidence: []Evidence{{SourceRequest, c.quote}}}
		if got := it.Dictated(Episode{UserRequest: c.request}); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

func TestDictatedNeedsTheModelToQuote(t *testing.T) {
	raw := Item{Op: "ADD", Kind: "BUSINESS_RULE", TopicKey: "cobranca.multa", Scope: "project", Title: "Multa de 5%", Body: "Multa de 5%.", Confidence: 0.9}
	e := Episode{UserRequest: "a multa é de 5%"}
	kept, _ := Verify(Extraction{Items: []Item{raw}}, e)
	if len(kept) != 1 || kept[0].Dictated(e) {
		t.Errorf("prova achada pela conferência ativou a regra: %+v", kept)
	}
}

func TestDictatedDate(t *testing.T) {
	turn := time.Date(2026, 12, 31, 15, 0, 0, 0, time.Local)
	for name, c := range map[string]struct {
		said, from string
		want       bool
		since      time.Time
	}{
		"sem data no pedido": {"a multa é de 5%", "2024-05-01", true, turn},
		"hoje":               {"a partir de hoje a multa é de 5%", "2026-12-31", true, turn},
		"amanhã":             {"a partir de amanhã a multa é de 5%", "2027-01-01", true, time.Date(2027, 1, 1, 0, 0, 0, 0, time.Local)},
		"dia e mês":          {"a multa é de 5% desde 03/11", "2026-11-03", true, time.Date(2026, 11, 3, 0, 0, 0, 0, time.Local)},
		"mês trocado":        {"a multa é de 5% desde 03/11", "2026-03-11", false, time.Date(2026, 3, 11, 0, 0, 0, 0, time.Local)},
		"por extenso":        {"a multa é de 5% desde 3 de novembro", "2026-11-03", true, time.Date(2026, 11, 3, 0, 0, 0, 0, time.Local)},
		"conta do modelo":    {"a multa é de 5% a partir de segunda", "2027-01-04", false, time.Date(2027, 1, 4, 0, 0, 0, 0, time.Local)},
	} {
		raw := Item{Op: "ADD", Kind: "BUSINESS_RULE", TopicKey: "cobranca.multa", Scope: "project", Title: "Multa de 5%", Body: "Multa de 5%.",
			Confidence: 0.9, ValidFrom: &c.from, Evidence: []Evidence{{SourceRequest, c.said}}}
		e := Episode{UserRequest: c.said, OccurredAt: turn}
		kept, dropped := Verify(Extraction{Items: []Item{raw}}, e)
		if len(kept) != 1 {
			t.Fatal(name, dropped)
		}
		if got := kept[0].Dictated(e); got != c.want || !kept[0].Since(turn).Equal(c.since) {
			t.Errorf("%s: %v, desde %v", name, got, kept[0].Since(turn))
		}
	}
}

// O pedido manda mudar a regra e o número só aparece no código. Mudança que o pedido não manda espera a pessoa.
func TestOrdered(t *testing.T) {
	diff := func(was, now string) string {
		return "--- a/src/r.ts\n+++ b/src/r.ts\n@@ -1,2 +1,2 @@\n const X = 1\n-" + was + "\n+" + now + "\n"
	}
	for name, c := range map[string]struct {
		request, old, title, was, now string
		want                          bool
	}{
		"contrato novo":     {"ajuste a taxa de serviço conforme o contrato novo", "Taxa de serviço de 5%", "Taxa de serviço de 7%", "const TAXA = 0.05", "const TAXA = 0.07", true},
		"mudou":             {"a multa de cancelamento mudou, aplique a nova", "Multa de cancelamento de 30%", "Multa de cancelamento de 10%", "const MULTA = 0.3", "const MULTA = 0.1", true},
		"outra unidade":     {"reduza a espera do banco emissor para o limite do contrato", "Chamada ao banco emissor expira em 10 segundos", "Chamada ao banco emissor expira em 4 segundos", "const ESPERA_MS = 10000", "const ESPERA_MS = 4000", true},
		"título reescrito":  {"mude a regra do lembrete de vencimento como combinamos na reunião", "Lembrete sai 2 dias antes do vencimento", "Lembrete enviado 5 dias antes do vencimento", "const DIAS_ANTES = 2", "const DIAS_ANTES = 5", true},
		"plural":            {"atualize a regra de pontos do programa de fidelidade", "1 ponto por real gasto", "3 pontos por real gasto", "const PONTOS_POR_REAL = 1", "const PONTOS_POR_REAL = 3", true},
		"biblioteca":        {"atualiza a biblioteca http dos webhooks", "Webhook reenviado até 4 vezes", "Webhook reenviado até 9 vezes", "const REENVIOS = 4", "const REENVIOS = 9", false},
		"refatoração":       {"refatora o módulo de saque do entregador", "Saque a partir de R$ 25", "Saque a partir de R$ 40", "const MINIMO = 25", "const MINIMO = 40", false},
		"ordem sobre outra": {"mude o valor do frete", "Taxa de serviço de 5%", "Taxa de serviço de 7%", "const TAXA = 0.05", "const TAXA = 0.07", false},
		"negada":            {"não mude a taxa de serviço do contrato", "Taxa de serviço de 5%", "Taxa de serviço de 7%", "const TAXA = 0.05", "const TAXA = 0.07", false},
		"pergunta":          {"ajuste a taxa de serviço conforme o contrato novo?", "Taxa de serviço de 5%", "Taxa de serviço de 7%", "const TAXA = 0.05", "const TAXA = 0.07", false},
		"valor inventado":   {"ajuste a taxa de serviço conforme o contrato novo", "Taxa de serviço de 5%", "Taxa de serviço de 8%", "const TAXA = 0.05", "const TAXA = 0.07", false},
		"antigo diferente":  {"ajuste a taxa de serviço conforme o contrato novo", "Taxa de serviço de 5%", "Taxa de serviço de 7%", "const TAXA = 0.06", "const TAXA = 0.07", false},
		"outra constante":   {"ajuste a taxa de serviço conforme o contrato novo", "Taxa de serviço de 5%", "Taxa de serviço de 7%", "const TAXA = 0.05", "const JUROS = 0.07", false},
	} {
		ref := 1
		it := Item{Op: "CONTRADICTS", TargetRef: &ref, Title: c.title, Body: c.title + ".", Confidence: 0.7, Evidence: []Evidence{{SourceDiff, c.now}}}
		e := Episode{UserRequest: c.request, Diff: diff(c.was, c.now), ActiveFacts: []ActiveFact{{Ref: 1, TopicKey: "a.b", Title: c.old, Body: c.old + "."}}}
		got, ok := it.Ordered(e)
		if ok != c.want {
			t.Errorf("%s: %v", name, ok)
		}
		if ok && (len(got.Evidence) != 2 || e.supports(got.Evidence[0]) != nil || e.supports(got.Evidence[1]) != nil) {
			t.Errorf("%s: provas = %+v", name, got.Evidence)
		}
	}
}

// Confirmação com outro valor ou de outra coisa não pode sumir com o que o usuário disse.
func TestConfirmMustRepeatTheFact(t *testing.T) {
	for name, c := range map[string]struct {
		target, title, said, op, want string
		dictated                      bool
	}{
		"igual":                    {"Devolução de nível aceita até 13 dias", "Devolução de nível aceita até 13 dias", "a devolução de nível é aceita até 13 dias", "CONFIRM", "Devolução de nível aceita até 13 dias", false},
		"número por extenso":       {"Pagamento aguardado por 2 dias", "Pagamento aguardado por 2 dias", "o pagamento é aguardado por dois dias", "CONFIRM", "Pagamento aguardado por 2 dias", false},
		"outro valor":              {"Pagamento aguardado por 2 dias", "Pagamento aguardado por 5 dias", "desfaça a mudança: o pagamento é aguardado por 5 dias", "CONTRADICTS", "Pagamento aguardado por 5 dias", true},
		"outro valor só na frase":  {"Pagamento aguardado por 2 dias", "Pagamento aguardado por 2 dias", "o pagamento é aguardado por 5 dias", "CONTRADICTS", "o pagamento é aguardado por 5 dias", false},
		"outro produto, título já": {"Devolução de nível aceita até 13 dias", "Devolução de serra aceita até 13 dias", "a devolução de serra é aceita até 13 dias", "ADD", "Devolução de serra aceita até 13 dias", false},
		"outro produto":            {"Devolução de nível aceita até 13 dias", "Devolução de nível aceita até 13 dias", "a devolução de serra é aceita até 13 dias", "ADD", "a devolução de serra é aceita até 13 dias", false},
	} {
		ref := 11
		e := Episode{UserRequest: c.said, ActiveFacts: []ActiveFact{{Ref: ref, TopicKey: "a.b", Title: c.target, Body: c.target + "."}}}
		raw := Item{Op: "CONFIRM", TargetRef: &ref, Kind: "BUSINESS_RULE", TopicKey: "a.b", Scope: "project", Title: c.title, Body: c.title + ".", Confidence: 0.9, Evidence: []Evidence{{SourceRequest, c.said}}}
		kept, dropped := Verify(Extraction{Items: []Item{raw}}, e)
		if len(kept) != 1 {
			t.Fatal(name, dropped)
		}
		if got := kept[0]; got.Op != c.op || got.Title != c.want || got.Dictated(e) != c.dictated {
			t.Errorf("%s: %s %q, ditada %v", name, got.Op, got.Title, got.Dictated(e))
		}
	}
}

// Regra nova que o modelo pôs no assunto de outra ganha assunto próprio e espera a pessoa.
func TestOwnTopic(t *testing.T) {
	const flute, delivery = "Devolução de flauta aceita em até 22 dias", "Entrega de compressor em até 9 dias"
	for name, c := range map[string]struct{ op, target, title, said, want, topic string }{
		"confirmação de outro produto": {"CONFIRM", flute, flute, "a devolução de pandeiro é aceita até 22 dias depois da compra", "ADD", "a.prazo-pandeiro"},
		"alvo de outra regra":          {"CONTRADICTS", delivery, "Devolução de compressor aceita até 16 dias", "a devolução de compressor é aceita até 16 dias depois da compra", "ADD", "a.prazo-devolucao"},
		"assunto copiado":              {"ADD", flute, "Devolução de pandeiro aceita em até 30 dias", "a devolução de pandeiro é aceita em até 30 dias", "ADD", "a.prazo-pandeiro"},
		"mudança dita":                 {"SUPERSEDE", "Senha expira a cada 90 dias", "Credencial do colaborador expira a cada 120 dias", "a credencial do colaborador passa a expirar a cada 120 dias", "SUPERSEDE", "a.prazo"},
		"mesma regra, outro valor":     {"CONTRADICTS", flute, "Devolução de flauta aceita em até 25 dias", "a devolução de flauta é aceita em até 25 dias", "CONTRADICTS", "a.prazo"},
	} {
		ref := 11
		e := Episode{UserRequest: c.said, ActiveFacts: []ActiveFact{{Ref: ref, TopicKey: "a.prazo", Title: c.target, Body: c.target + "."}}}
		raw := Item{Op: c.op, Kind: "BUSINESS_RULE", TopicKey: "a.prazo", Scope: "project", SingleValue: true, Title: c.title, Body: c.title + ".", Confidence: 0.9,
			Evidence: []Evidence{{SourceRequest, c.said}}}
		if c.op != "ADD" {
			raw.TargetRef = &ref
		}
		kept, dropped := Verify(Extraction{Items: []Item{raw}}, e)
		if len(kept) != 1 {
			t.Fatal(name, dropped)
		}
		got := kept[0]
		if got.Op != c.want || got.TopicKey != c.topic || (got.Op == "ADD") != (got.TargetRef == nil) || (got.Op == "ADD" && got.Dictated(e)) {
			t.Errorf("%s: %s %s, ditada %v", name, got.Op, got.TopicKey, got.Dictated(e))
		}
	}
}
