package extractor

import "testing"

func TestCleanTopic(t *testing.T) {
	for raw, want := range map[string]string{
		"cobranca.multa":             "cobranca.multa",
		"entrega.frete_gratis":       "entrega.frete-gratis",
		"Vale-Refeição.valor diário": "vale-refeicao.valor-diario",
		" auth/login . tentativas_ ": "auth-login.tentativas",
		// Chaves que o modelo devolveu na checagem de 30/12/2026 e que a conferência recusava.
		"seguranca.senha_tamanho_minimo": "seguranca.senha-tamanho-minimo",
		"pontos.acumulo_por_real":        "pontos.acumulo-por-real",
		"notificacao.sms_saida_entrega":  "notificacao.sms-saida-entrega",
	} {
		got := cleanTopic(raw)
		if got != want || !topicFormat.MatchString(got) {
			t.Errorf("%q virou %q, esperado %q", raw, got, want)
		}
	}
	for _, raw := range []string{"", "..", "preço€", "a.b.c.d.e.f"} {
		if topicFormat.MatchString(cleanTopic(raw)) {
			t.Errorf("%q não podia passar", raw)
		}
	}
}
