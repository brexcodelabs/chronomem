package scrub

import (
	"strings"
	"testing"
)

func TestMasksSecrets(t *testing.T) {
	random := "q7Zp2LxV9aTn4RfKs8" + "WcYb3HgJd6MvEu"
	cases := map[string]string{
		"private_key":    "-----BEGIN RSA PRIVATE KEY-----\nMIIabc123\n-----END RSA PRIVATE KEY-----",
		"aws_key_id":     "id AKIA" + "IOSFODNN7EXAMPLE fim",
		"github_token":   "ghp_" + strings.Repeat("a1B2", 9),
		"llm_key":        "sk-or-v1-" + strings.Repeat("ab12", 10),
		"stripe_key":     "sk_live_" + strings.Repeat("x9Y8", 5),
		"jwt":            "eyJhbGciOiJI.eyJzdWIiOiIx.SflKxwRJSMeK",
		"url_password":   "postgres://app:hunter2secret@db:5432/x",
		"bearer":         "Authorization: Bearer abcdef0123456789abcdef",
		"assignment":     `senha := "minhaSenha123"`,
		"env_assignment": "+DB_PASSWORD=supersecreta",
		"cpf":            "cliente 123.456.789-09",
		"entropy":        "valor " + random,
	}
	for name, in := range cases {
		out, hits := Text(in)
		if hits[name] != 1 || !strings.Contains(out, "[REDACTED:"+name+"]") {
			t.Errorf("%s: saída %q, acertos %v", name, out, hits)
		}
		if again, h := Text(out); again != out || len(h) != 0 {
			t.Errorf("%s: não é idempotente: %q %v", name, again, h)
		}
	}
}

func TestKeepsCode(t *testing.T) {
	for _, in := range []string{
		"if (valor >= 100) { aplicarMulta(valor) }",
		"commit 028bb33f610e482a2effb03dc6e7cc5584638fc1",
		"id 01a2c858-5e4e-793c-9bd3-eb881cace9e8",
		"src/modules/cobranca/services/calcularMultaAtraso.ts",
		"token := os.Getenv(\"API_TOKEN\")",
		"const maxTokensPerRequest = 4096",
		"DB_PASSWORD=$DB_PASSWORD",
		"calcularMultaPorAtrasoComJurosCompostos2024",
	} {
		if out, hits := Text(in); out != in {
			t.Errorf("falso positivo: %q -> %q %v", in, out, hits)
		}
	}
}
