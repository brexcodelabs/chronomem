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

// locate monta os candidatos como o cliente faz: só o que é novo ou diferente de before.
func locate(a Anchor, before, now map[string]string) Match {
	others := map[string]Candidate{}
	for p, text := range now {
		old, existed := before[p]
		if existed && old == text {
			continue
		}
		c := Candidate{Now: Parse(text)}
		if existed {
			c.Before = Parse(old)
		}
		others[p] = c
	}
	var own *File
	if text, ok := now[a.Path]; ok {
		own = Parse(text)
	}
	return Locate(a, own, others)
}

func TestLocate(t *testing.T) {
	header, other := "import { x } from './x'\n\n", "export const versao = '1.0.0'\nexport function nada() { return null }\n"
	original := header + rule + "\n"
	before := map[string]string{"src/multa.ts": original, "src/copia.ts": original}
	a := New("src/multa.ts", Normalize(rule))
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
		{"editada e copiada antes", map[string]string{"src/multa.ts": strings.Replace(original, "0.02", "0.05", 1), "src/multa.old.ts": original}, Changed, "src/multa.ts"},
		{"apagada, mas a cópia antiga mexeu em outra parte", map[string]string{"src/multa.ts": other, "src/copia.ts": original + other}, Missing, "src/multa.ts"},
		{"renomeado e editado", map[string]string{"src/b.ts": strings.Replace(original, "0.02", "0.03", 1)}, Changed, "src/b.ts"},
		{"apagado", map[string]string{"src/outro.ts": other}, Missing, "src/multa.ts"},
	}
	for _, c := range cases {
		if m := locate(a, before, c.files); m.State != c.state || m.Path != c.path {
			t.Errorf("%s: %+v, esperado %s em %q", c.name, m, c.state, c.path)
		}
	}
	short := New("a.ts", Normalize("const MAX = 3"))
	if m := locate(short, map[string]string{"a.ts": "const MAX = 3"}, map[string]string{"a.ts": "const MAX = 5"}); m.State != Missing {
		t.Errorf("trecho curto não pode casar por semelhança: %+v", m)
	}
}

func TestRegionShowsCurrentCode(t *testing.T) {
	a := New("a.ts", Normalize(rule))
	now := "const antes = 1\n" + strings.Replace(rule, "0.02", "0.05", 1) + "\nconst depois = 2\n"
	if got, want := Parse(now).Region(a), Normalize(strings.Replace(rule, "0.02", "0.05", 1)); got != want {
		t.Errorf("trecho = %q\nesperado %q", got, want)
	}
	condition := New("a.ts", Normalize("total >= 200"))
	if got := Parse("if (total >= 200 && uf === 'SP') {").Region(condition); got != `total > = 200 & & uf = = = " SP " )` {
		t.Errorf("condição nova não apareceu: %q", got)
	}
}

func TestNormalize(t *testing.T) {
	if a, b := Normalize("foo('a', {b: 1,});\n// nota\n"), Normalize("foo(\n  \"a\",\n  { b: 1 }\n)"); a != b {
		t.Errorf("formatador mudou o trecho: %q e %q", a, b)
	}
	// O trecho gravado precisa casar com ele mesmo.
	for _, code := range []string{rule, "#include <x>", "a--b", "url = 'https://x.com/*'"} {
		if !Parse(code).Contains(New("a", Normalize(code))) {
			t.Errorf("não achou o próprio trecho: %q", code)
		}
	}
	for snippet, weak := range map[string]bool{"}": true, "return;": true, "// só comentário": true, "x)": true, "LIMITE = 10": false} {
		if Weak(Normalize(snippet)) != weak {
			t.Errorf("Weak(%q) deveria ser %v", snippet, weak)
		}
	}
}

func FuzzParse(f *testing.F) {
	f.Add(rule, "a b c d e f g h i j k l m")
	f.Fuzz(func(t *testing.T, content, snippet string) {
		a := New("a", Normalize(snippet))
		file := Parse(content)
		file.Contains(a)
		if s := file.similarity(a); s < 0 || s > 1 {
			t.Errorf("semelhança %v", s)
		}
		file.Region(a)
		file.Edge(a)
	})
}
