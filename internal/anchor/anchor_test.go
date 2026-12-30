package anchor

import (
	"strings"
	"testing"
)

const rule = `export function calcularMulta(valor: number, dias: number): number {
  if (valor < 100) return 0
  const juros = valor * 0.02
  const mora = (valor * 0.00033) * dias
  return Math.round((juros + mora) * 100) / 100
}`

func TestLocate(t *testing.T) {
	header, other := "import { x } from './x'\n\n", "export const versao = '1.0.0'\nexport function nada() { return null }\n"
	original := header + rule + "\n"
	a := New("src/multa.ts", original, rule)
	cases := []struct {
		name  string
		files map[string]string
		state State
		path  string
	}{
		{"intacto", map[string]string{"src/multa.ts": original}, OK, "src/multa.ts"},
		{"mudou outra parte do arquivo", map[string]string{"src/multa.ts": header + other + rule}, OK, "src/multa.ts"},
		{"reformatado", map[string]string{"src/multa.ts": strings.ReplaceAll(original, "\n  ", "\n\t\t")}, OK, "src/multa.ts"},
		{"arquivo renomeado", map[string]string{"src/cobranca/multa.ts": original}, Moved, "src/cobranca/multa.ts"},
		{"função extraída para outro arquivo", map[string]string{"src/multa.ts": other, "src/juros.ts": other + rule}, Moved, "src/juros.ts"},
		{"regra editada", map[string]string{"src/multa.ts": strings.Replace(original, "valor < 100", "valor <= 100", 1)}, Changed, "src/multa.ts"},
		{"renomeado e editado", map[string]string{"src/b.ts": strings.Replace(original, "0.02", "0.03", 1)}, Changed, "src/b.ts"},
		{"apagado", map[string]string{"src/outro.ts": other}, Missing, ""},
	}
	for _, c := range cases {
		if m := Locate(a, c.files); m.State != c.state || m.Path != c.path {
			t.Errorf("%s: %+v, esperado %s em %q", c.name, m, c.state, c.path)
		}
	}
	short := New("a.ts", "const MAX = 3", "const MAX = 3")
	if m := Locate(short, map[string]string{"a.ts": "const MAX = 5"}); m.State != Missing {
		t.Errorf("trecho curto não pode casar por semelhança: %+v", m)
	}
}
