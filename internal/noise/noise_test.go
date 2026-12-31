package noise

import "testing"

func TestClassify(t *testing.T) {
	ch := func(p, del, add string) []FileChange {
		return []FileChange{{Path: p, Removed: []string{del}, Added: []string{add}}}
	}
	cases := []struct {
		name, intent string
		files        []FileChange
		noise        bool
	}{
		{"css", "arruma o botão", ch("web/a.css", "color:red", "color:blue"), true},
		{"lockfile", "atualiza", ch("api/package-lock.json", "1", "2"), true},
		{"espaço", "formata", ch("a.ts", "if(a){b()}", "if (a) { b() }"), true},
		{"comentário", "comenta", ch("a.ts", "// velho", "// novo"), true},
		{"className", "alinha o botão", ch("a.tsx", `<Btn className="p-2" onClick={x}>`, `<Btn className="p-4" onClick={x}>`), true},
		{"operador", "corrige o cálculo", ch("a.ts", "if (valor > 100) {", "if (valor >= 100) {"), false},
		{"literal", "ajusta", ch("a.ts", "const MAX = 3", "const MAX = 5"), false},
		{"handler junto do estilo", "arruma o botão", ch("a.tsx", `<Btn className="p-2" onClick={salvar}>`, `<Btn className="p-4" onClick={excluir}>`), false},
		{"indentação em python", "ajusta", ch("a.py", "    return x", "        return x"), false},
		{"include em C não é comentário", "ajusta", ch("a.c", "#define MAX 3", "#define MAX 5"), false},
		{"decisão sem arquivo", "vamos usar Postgres no lugar do MySQL", nil, false},
		{"pergunta sem arquivo", "o que faz esta função?", nil, true},
		{"regra ditada sem arquivo", "a multa por atraso agora é 5%", nil, false},
		{"restrição sem arquivo", "só o administrador pode excluir cliente", nil, false},
		{"pergunta com agora", "quanto é a multa agora?", nil, true},
		{"cor sem número", "muda a cor do botão", ch("a.css", "red", "green"), true},
		{"arquivo grande", "ajusta a tabela", []FileChange{{Path: "tabela.sql", Unread: true}}, false},
		{"binário", "ajusta", []FileChange{{Path: "dados.db", Unread: true, Binary: true}}, true},
		{"imagem grande", "ajusta", []FileChange{{Path: "logo.png", Unread: true}}, true},
		{"regra com css", "a partir de hoje o botão deve ser verde", ch("a.css", "red", "green"), false},
	}
	for _, c := range cases {
		if v := Classify(c.intent, c.files); v.Noise != c.noise {
			t.Errorf("%s: noise=%v (%s), esperado %v", c.name, v.Noise, v.Reason, c.noise)
		}
	}
}
