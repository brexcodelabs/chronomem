package extractor

import (
	"strings"
	"testing"
	"time"
)

// Redações reais do modelo, tiradas das medições de 31/12/2026: o usuário pediu a mudança e ela ficou esperando.
func TestRequestedChangeIsNotHeld(t *testing.T) {
	const (
		sms     = "Cliente recebe SMS ao pedido sair para entrega"
		smsBody = "Quando o pedido sai para entrega, o cliente recebe um aviso por SMS."
		channel = "quando o entregador sai, a mensagem para o comprador agora vai pelo WhatsApp"
		queue   = "troque a fila do serviço de e-mail pela que a infraestrutura escolheu"
		rabbit  = "Fila do serviço de e-mail é RabbitMQ"
		gcs     = "Imagens de produtos ficam no Google Cloud Storage"
		gcsBody = "As imagens dos produtos são armazenadas no Google Cloud Storage. O módulo define o armazenamento como 'gcs'."
		back    = "a migração não deu certo: as imagens dos produtos voltam para o S3"
		boss    = "devolução de dinheiro de valor alto agora tem que passar pelo gerente financeiro, não mais por quem coordena a equipe"
		aval    = "Reembolso acima de R$ 500 exige aval do supervisor"
		manager = "Reembolso acima de R$ 500 exige aval do gerente financeiro"
		flight  = "no voo internacional a antecedência do check-in sobe para 4 horas"
		hours   = "Antecedência de check-in por tipo de voo"
		three   = "O check-in abre com antecedência de 1 hora para voo nacional, 3 horas para voo internacional e 2 horas para voo fretado."
		four    = "O check-in de voo internacional abre com antecedência de 4 horas. Voo nacional mantém 1 hora e voo fretado mantém 2 horas."
	)
	for name, c := range map[string]struct {
		request, old, oldBody, was, now, op, title, body, neighbour string
		final                                                       string
		quote                                                       Evidence
		want                                                        bool
	}{
		"canal": {channel, sms, smsBody, "const canal = 'sms'", "const canal = 'whatsapp'", "CONTRADICTS",
			"Aviso de saída para entrega por WhatsApp", "Quando o pedido sai para entrega, o comprador recebe a mensagem pelo WhatsApp. O fato anterior previa SMS.", "", "", Evidence{SourceRequest, channel}, true},
		"canal de duas regras": {channel, sms, smsBody, "const canal = 'sms'", "const canal = 'whatsapp'", "CONTRADICTS",
			"Aviso de saída para entrega por WhatsApp", "O comprador recebe a mensagem pelo WhatsApp.", "Cobrança vencida avisa por SMS", "", Evidence{SourceRequest, channel}, false},
		"canal sem o código": {channel, sms, smsBody, "const x = 1", "const x = 2", "CONTRADICTS",
			"Aviso de saída para entrega por WhatsApp", "O comprador recebe a mensagem pelo WhatsApp.", "", "", Evidence{SourceRequest, channel}, false},
		"fila só no código": {queue, rabbit, "O serviço de e-mail usa RabbitMQ como fila de mensagens.", "const fila = criarFila('rabbitmq')", "const fila = criarFila('sqs')", "SUPERSEDE",
			"Fila do serviço de e-mail é SQS", "O serviço de e-mail usa Amazon SQS como fila de mensagens, escolhida pela infraestrutura.", "", "", Evidence{SourceRequest, queue}, true},
		"fila sem ordem": {"arruma o envio do serviço de e-mail, que agora cai na fila errada", rabbit, "Usa RabbitMQ.", "const fila = criarFila('rabbitmq')", "const fila = criarFila('sqs')", "SUPERSEDE",
			"Fila do serviço de e-mail é SQS", "O serviço de e-mail usa SQS.", "", "", Evidence{SourceDiff, "const fila = criarFila('sqs')"}, false},
		"fila com detalhe inventado": {queue, rabbit, "Usa RabbitMQ.", "const fila = criarFila('rabbitmq')", "const fila = criarFila('sqs')", "SUPERSEDE",
			"Fila criptografada do serviço de e-mail é SQS", "O serviço de e-mail usa SQS.", "", "Fila do serviço de e-mail é SQS", Evidence{SourceRequest, queue}, true},
		"volta": {back, gcs, gcsBody, "const armazenamento = 'gcs'", "const armazenamento = 's3'", "SUPERSEDE",
			"Imagens de produtos ficam no Amazon S3", "As imagens dos produtos são armazenadas no Amazon S3. O módulo de imagens define o armazenamento como 's3' em src/imagens.ts.", "", "", Evidence{SourceRequest, back}, true},
		"volta, outra redação": {back, gcs, gcsBody, "const armazenamento = 'gcs'", "const armazenamento = 's3'", "CONTRADICTS",
			"Imagens de produtos voltam para S3 (valor 's3')", "As imagens dos produtos são armazenadas no S3, no lugar do 'gcs' do fato anterior.", "", "", Evidence{SourceRequest, "as imagens dos produtos voltam para o S3"}, true},
		"quem saiu": {boss, aval, "Reembolsos acima de R$ 500 precisam da aprovação do supervisor antes de serem pagos.", "const aprovador = 'supervisor'", "const aprovador = 'gerente_financeiro'", "SUPERSEDE",
			manager, "Devoluções de dinheiro de valor alto precisam da aprovação do gerente financeiro antes de serem pagas. O supervisor da equipe não aprova mais esses casos.", "", "", Evidence{SourceRequest, boss}, true},
		"quem saiu, invertido": {boss, aval, "Reembolsos acima de R$ 500 precisam da aprovação do supervisor.", "const aprovador = 'supervisor'", "const aprovador = 'gerente_financeiro'", "SUPERSEDE",
			manager, "O gerente financeiro não aprova mais esses casos.", "", manager, Evidence{SourceRequest, boss}, true},
		"citou só o código": {flight, hours, three, "const HORAS = { nacional: 1, internacional: 3, fretado: 2 }", "const HORAS = { nacional: 1, internacional: 4, fretado: 2 }", "CONTRADICTS",
			"Check-in internacional com 4 horas de antecedência", four, "", "", Evidence{SourceDiff, "internacional: 4"}, true},
		"citou só o código, sem o pedido dizer": {"arruma a tela do check-in", hours, three, "const HORAS = { nacional: 1, internacional: 3, fretado: 2 }", "const HORAS = { nacional: 1, internacional: 4, fretado: 2 }", "CONTRADICTS",
			"Check-in internacional com 4 horas de antecedência", four, "", "", Evidence{SourceDiff, "internacional: 4"}, false},
		"número de outra coisa": {"agora mostra 4 colunas na tela do painel", hours, three, "const HORAS = { nacional: 1, internacional: 3, fretado: 2 }", "const HORAS = { nacional: 1, internacional: 4, fretado: 2 }", "CONTRADICTS",
			"Check-in internacional com 4 horas de antecedência", four, "", "", Evidence{SourceDiff, "internacional: 4"}, false},
		"nome que já estava no corpo": {back, gcs, "As imagens dos produtos ficam no Google Cloud Storage, que substituiu o S3. O armazenamento é 'gcs'.", "const armazenamento = 'gcs'", "const armazenamento = 's3'", "SUPERSEDE",
			"Imagens de produtos ficam no S3", "As imagens dos produtos ficam no Amazon S3. O armazenamento no Google Cloud Storage (GCS) foi revertido.", "", "", Evidence{SourceRequest, back}, true},
		"título com palavra a mais": {queue, rabbit, "O serviço de e-mail usa RabbitMQ.", "const fila = criarFila('rabbitmq')", "const fila = criarFila('sqs')", "SUPERSEDE",
			"Fila do e-mail passa a ser SQS", "O serviço de e-mail usa Amazon SQS como fila de mensagens. A escolha foi feita pela infraestrutura.", "", "Fila do serviço de e-mail é SQS", Evidence{SourceRequest, queue}, true},
		"título com outras palavras": {channel, sms, smsBody, "const canal = 'sms'", "const canal = 'whatsapp'", "CONTRADICTS",
			"Aviso de saída para entrega via WhatsApp", "Quando o pedido sai para entrega, o cliente recebe a mensagem pelo WhatsApp.", "", "Cliente recebe WhatsApp ao pedido sair para entrega", Evidence{SourceRequest, channel}, true},
		"limite que sumiria": {boss, aval, "Reembolsos acima de R$ 500 precisam da aprovação do supervisor.", "const aprovador = 'supervisor'", "const aprovador = 'gerente_financeiro'", "SUPERSEDE",
			"Devolução de valor alto exige aval do gerente financeiro", "Devoluções de dinheiro de valor alto passam pelo gerente financeiro.", "", manager, Evidence{SourceRequest, boss}, true},
	} {
		ref := 2
		e := Episode{UserRequest: c.request, OccurredAt: time.Date(2026, 12, 31, 10, 0, 0, 0, time.Local),
			Diff:        "--- a/src/r.ts\n+++ b/src/r.ts\n@@ -1 +1 @@\n-" + c.was + "\n+" + c.now + "\n",
			ActiveFacts: []ActiveFact{{Ref: ref, TopicKey: "a.b", Title: c.old, Body: c.oldBody}}}
		if c.neighbour != "" {
			e.ActiveFacts = append(e.ActiveFacts, ActiveFact{Ref: 3, TopicKey: "c.d", Title: c.neighbour, Body: c.neighbour + "."})
		}
		kept, dropped := Verify(Extraction{Items: []Item{{Op: c.op, TargetRef: &ref, Kind: "BUSINESS_RULE", TopicKey: "a.b", Scope: "project", SingleValue: true,
			Title: c.title, Body: c.body, Confidence: 0.8, Evidence: []Evidence{c.quote}}}}, e)
		if len(kept) != 1 {
			t.Fatal(name, dropped)
		}
		final, got := kept[0].Dictate(e)
		if !got {
			final, got = kept[0].Order(e)
		}
		if got && c.final != "" && final.Title != c.final {
			t.Errorf("%s: título %q", name, final.Title)
		}
		if got && strings.Contains(final.Body, "não aprova mais esses casos") && strings.Contains(final.Body, "O gerente") {
			t.Errorf("%s: o corpo invertido ficou: %q", name, final.Body)
		}
		if got != c.want {
			t.Errorf("%s: vale na hora = %v; %s", name, got, strings.TrimSpace(kept[0].said()))
		}
	}
}
