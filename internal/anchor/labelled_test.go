package anchor

import (
	"maps"
	"strings"
	"testing"
)

type tree = map[string]string

// change é uma mudança rotulada à mão: alert diz se uma pessoa quer ser avisada, porque a regra pode ter mudado.
type change struct {
	name  string
	alert bool
	apply func(tree)
}

func edit(path, old, now string) func(tree) {
	return func(f tree) {
		if !strings.Contains(f[path], old) {
			panic(path + " não contém " + old)
		}
		f[path] = strings.Replace(f[path], old, now, 1)
	}
}

func move(from, to string) func(tree) {
	return func(f tree) { f[to] = f[from]; delete(f, from) }
}

func put(path, text string) func(tree) { return func(f tree) { f[path] = text } }
func remove(path string) func(tree)    { return func(f tree) { delete(f, path) } }

func all(steps ...func(tree)) func(tree) {
	return func(f tree) {
		for _, step := range steps {
			step(f)
		}
	}
}

type subject struct {
	name, path, text, snippet string
	extra                     tree
	changes                   []change
}

var subjects = []subject{
	{"multa em TypeScript", "src/multa.ts",
		"import { arredondar } from './util'\n\nexport function multa(valor: number): number {\n  if (valor < 100) return 0\n  return arredondar(valor * 0.02)\n}\n\nexport function juros(valor: number, dias: number): number {\n  return valor * 0.00033 * dias\n}\n",
		"if (valor < 100) return 0\n  return arredondar(valor * 0.02)", tree{"src/util.ts": "export const arredondar = (n: number) => Math.round(n * 100) / 100\n"},
		[]change{
			{"outra função mudou", false, edit("src/multa.ts", "0.00033", "0.0005")},
			{"import novo", false, edit("src/multa.ts", "import {", "import { log } from './log'\nimport {")},
			{"ponto e vírgula", false, all(edit("src/multa.ts", "return 0", "return 0;"), edit("src/multa.ts", "0.02)", "0.02);"))},
			{"pasta renomeada", false, all(move("src/multa.ts", "app/cobranca/multa.ts"), move("src/util.ts", "app/cobranca/util.ts"))},
			{"comentário no meio", false, edit("src/multa.ts", "  return arredondar", "  // 2% sobre o total\n  return arredondar")},
			{"piso mudou", true, edit("src/multa.ts", "valor < 100", "valor < 50")},
			{"taxa mudou", true, edit("src/multa.ts", "0.02", "0.05")},
			{"operador mudou", true, edit("src/multa.ts", "valor < 100", "valor <= 100")},
			{"piso removido", true, edit("src/multa.ts", "  if (valor < 100) return 0\n", "")},
			{"arquivo apagado", true, remove("src/multa.ts")},
		}},
	{"limite de tentativas em Python", "auth/login.py",
		"import time\n\nMAX_TENTATIVAS = 5\nBLOQUEIO_SEGUNDOS = 15 * 60\n\n\ndef bloqueado(usuario):\n    return usuario.falhas >= MAX_TENTATIVAS\n",
		"MAX_TENTATIVAS = 5\nBLOQUEIO_SEGUNDOS = 15 * 60", nil,
		[]change{
			{"função nova", false, edit("auth/login.py", "def bloqueado", "def registrar(usuario):\n    usuario.falhas += 1\n\n\ndef bloqueado")},
			{"comentário acima", false, edit("auth/login.py", "MAX_TENTATIVAS = 5", "# pedido do cliente\nMAX_TENTATIVAS = 5")},
			{"movido para config", false, all(edit("auth/login.py", "MAX_TENTATIVAS = 5\nBLOQUEIO_SEGUNDOS = 15 * 60\n", "from auth.config import MAX_TENTATIVAS\n"), put("auth/config.py", "MAX_TENTATIVAS = 5\nBLOQUEIO_SEGUNDOS = 15 * 60\n"))},
			{"arquivo renomeado", false, move("auth/login.py", "auth/entrada.py")},
			{"linha em branco entre as duas", false, edit("auth/login.py", "= 5\n", "= 5\n\n")},
			{"limite mudou", true, edit("auth/login.py", "= 5", "= 3")},
			{"tempo mudou", true, edit("auth/login.py", "15 * 60", "30 * 60")},
			{"limite mudou e um teste guarda o antigo", true, all(edit("auth/login.py", "= 5", "= 10"), edit("tests/test_login.py", "antigo = True", "antigo = False"))},
			{"bloqueio removido", true, edit("auth/login.py", "BLOQUEIO_SEGUNDOS = 15 * 60\n", "")},
			{"lido do ambiente", true, edit("auth/login.py", "= 5", "= int(os.environ['MAX_TENTATIVAS'])")},
		}},
	{"permissão em Go", "internal/pedido/excluir.go",
		"package pedido\n\nimport \"errors\"\n\nfunc Excluir(u Usuario, p Pedido) error {\n\tif u.Papel != \"admin\" && u.Papel != \"gerente\" {\n\t\treturn errors.New(\"sem permissão\")\n\t}\n\treturn apagar(p)\n}\n",
		"if u.Papel != \"admin\" && u.Papel != \"gerente\" {\n\t\treturn errors.New(\"sem permissão\")\n\t}", nil,
		[]change{
			{"log antes da checagem", false, edit("internal/pedido/excluir.go", "\tif u.Papel", "\tregistrar(u, p)\n\tif u.Papel")},
			{"log depois da checagem", false, edit("internal/pedido/excluir.go", "\treturn apagar(p)", "\tregistrar(u, p)\n\treturn apagar(p)")},
			{"pacote movido", false, move("internal/pedido/excluir.go", "internal/vendas/excluir.go")},
			{"função renomeada", false, edit("internal/pedido/excluir.go", "func Excluir", "func Remover")},
			{"mensagem do erro mudou", false, edit("internal/pedido/excluir.go", "sem permissão", "você não pode excluir pedidos")},
			{"gerente perdeu a permissão", true, edit("internal/pedido/excluir.go", " && u.Papel != \"gerente\"", "")},
			{"vendedor ganhou a permissão", true, edit("internal/pedido/excluir.go", "\"gerente\" {", "\"gerente\" && u.Papel != \"vendedor\" {")},
			{"papel trocado", true, edit("internal/pedido/excluir.go", "\"gerente\"", "\"supervisor\"")},
			{"checagem removida", true, edit("internal/pedido/excluir.go", "\tif u.Papel != \"admin\" && u.Papel != \"gerente\" {\n\t\treturn errors.New(\"sem permissão\")\n\t}\n", "")},
			{"movido e trocado", true, all(edit("internal/pedido/excluir.go", "\"admin\"", "\"dono\""), move("internal/pedido/excluir.go", "internal/vendas/excluir.go"))},
		}},
	{"desconto em Java", "src/main/java/loja/Desconto.java",
		"package loja;\n\npublic class Desconto {\n    private static final BigDecimal MAXIMO = new BigDecimal(\"0.15\");\n\n    public BigDecimal aplicar(BigDecimal valor, BigDecimal pedido) {\n        BigDecimal taxa = pedido.min(MAXIMO);\n        return valor.subtract(valor.multiply(taxa));\n    }\n}\n",
		"private static final BigDecimal MAXIMO = new BigDecimal(\"0.15\");", nil,
		[]change{
			{"método novo", false, edit("src/main/java/loja/Desconto.java", "    public BigDecimal", "    public BigDecimal maximo() {\n        return MAXIMO;\n    }\n\n    public BigDecimal")},
			{"javadoc", false, edit("src/main/java/loja/Desconto.java", "    private static", "    /**\n     * Teto combinado com o comercial.\n     */\n    private static")},
			{"pacote movido", false, move("src/main/java/loja/Desconto.java", "src/main/java/loja/preco/Desconto.java")},
			{"indentação com tab", false, edit("src/main/java/loja/Desconto.java", "    private", "\tprivate")},
			{"ficou visível no pacote", false, edit("src/main/java/loja/Desconto.java", "private static", "static")},
			{"teto mudou", true, edit("src/main/java/loja/Desconto.java", "0.15", "0.20")},
			{"teto por cliente", true, edit("src/main/java/loja/Desconto.java", "new BigDecimal(\"0.15\")", "Config.teto()")},
			{"classe apagada", true, remove("src/main/java/loja/Desconto.java")},
			{"constante apagada", true, edit("src/main/java/loja/Desconto.java", "    private static final BigDecimal MAXIMO = new BigDecimal(\"0.15\");\n", "")},
			{"movido e trocado", true, all(edit("src/main/java/loja/Desconto.java", "0.15", "0.10"), move("src/main/java/loja/Desconto.java", "src/main/java/loja/preco/Desconto.java"))},
		}},
	{"frete em SQL", "db/frete.sql",
		"CREATE VIEW frete AS\nSELECT id,\n       CASE WHEN total >= 200 AND uf IN ('SP', 'RJ') THEN 0\n            ELSE peso * 1.8 END AS valor\n  FROM pedidos;\n",
		"CASE WHEN total >= 200 AND uf IN ('SP', 'RJ') THEN 0\n            ELSE peso * 1.8 END AS valor", nil,
		[]change{
			{"coluna nova", false, edit("db/frete.sql", "SELECT id,", "SELECT id, cliente_id,")},
			{"quebra de linha", false, edit("db/frete.sql", " THEN 0", "\n            THEN 0")},
			{"comentário", false, edit("db/frete.sql", "            ELSE", "            -- por quilo\n            ELSE")},
			{"virou migração", false, move("db/frete.sql", "db/migrations/0007_frete.sql")},
			{"filtro no fim", false, edit("db/frete.sql", "FROM pedidos", "FROM pedidos WHERE ativo")},
			{"mínimo mudou", true, edit("db/frete.sql", "200", "300")},
			{"estado novo", true, edit("db/frete.sql", "'RJ'", "'RJ', 'MG'")},
			{"preço por quilo mudou", true, edit("db/frete.sql", "1.8", "2.1")},
			{"estado removido", true, edit("db/frete.sql", ", 'RJ'", "")},
			{"frete grátis acabou", true, edit("db/frete.sql", "CASE WHEN total >= 200 AND uf IN ('SP', 'RJ') THEN 0\n            ELSE peso * 1.8 END", "peso * 1.8")},
		}},
	{"retenção em YAML", "config/logs.yaml",
		"logs:\n  nivel: info\n  retencao_dias: 90\n  destino: s3\nfila:\n  tamanho: 100\n",
		"retencao_dias: 90", nil,
		[]change{
			{"outra chave mudou", false, edit("config/logs.yaml", "tamanho: 100", "tamanho: 500")},
			{"chave vizinha mudou", false, edit("config/logs.yaml", "nivel: info", "nivel: warn")},
			{"arquivo movido", false, move("config/logs.yaml", "deploy/config/logs.yaml")},
			{"comentário no arquivo", false, edit("config/logs.yaml", "  retencao", "  # exigência do jurídico\n  retencao")},
			{"indentação", false, edit("config/logs.yaml", "  retencao_dias", "    retencao_dias")},
			{"retenção mudou", true, edit("config/logs.yaml", "90", "30")},
			{"retenção removida", true, edit("config/logs.yaml", "  retencao_dias: 90\n", "")},
			{"arquivo apagado", true, remove("config/logs.yaml")},
			{"unidade mudou", true, edit("config/logs.yaml", "retencao_dias: 90", "retencao_meses: 90")},
			{"comentada", true, edit("config/logs.yaml", "  retencao_dias", "  # retencao_dias")},
		}},
	{"parcelas em React", "web/Parcelas.jsx",
		"export function Parcelas({ total }) {\n  const maximo = total >= 300 ? 6 : 3\n  const opcoes = Array.from({ length: maximo }, (_, i) => i + 1)\n  return <select>{opcoes.map(n => <option key={n}>{n}x</option>)}</select>\n}\n",
		"const maximo = total >= 300 ? 6 : 3\n  const opcoes = Array.from({ length: maximo }, (_, i) => i + 1)", nil,
		[]change{
			{"estilo", false, edit("web/Parcelas.jsx", "<select>", "<select className=\"campo\">")},
			{"componente renomeado", false, edit("web/Parcelas.jsx", "function Parcelas", "function SeletorDeParcelas")},
			{"arquivo virou pasta", false, move("web/Parcelas.jsx", "web/parcelas/index.jsx")},
			{"formatador", false, edit("web/Parcelas.jsx", "const opcoes = Array.from({ length: maximo }, (_, i) => i + 1)", "const opcoes = Array.from(\n    { length: maximo },\n    (_, i) => i + 1,\n  );")},
			{"variável renomeada no trecho", false, all(edit("web/Parcelas.jsx", "const opcoes", "const lista"), edit("web/Parcelas.jsx", "opcoes.map", "lista.map"))},
			{"máximo mudou", true, edit("web/Parcelas.jsx", "? 6", "? 12")},
			{"piso mudou", true, edit("web/Parcelas.jsx", "300", "500")},
			{"sem piso", true, edit("web/Parcelas.jsx", "total >= 300 ? 6 : 3", "6")},
			{"começa em 2", true, edit("web/Parcelas.jsx", "i + 1", "i + 2")},
			{"componente trocado", true, edit("web/Parcelas.jsx", "const maximo = total >= 300 ? 6 : 3\n  const opcoes = Array.from({ length: maximo }, (_, i) => i + 1)", "const opcoes = useParcelas(total)")},
		}},
	{"senha em PHP", "app/Senha.php",
		"<?php\nclass Senha\n{\n    public function valida(string $senha): bool\n    {\n        return strlen($senha) >= 12\n            && preg_match('/[0-9]/', $senha) === 1\n            && preg_match('/[A-Z]/', $senha) === 1;\n    }\n}\n",
		"return strlen($senha) >= 12\n            && preg_match('/[0-9]/', $senha) === 1\n            && preg_match('/[A-Z]/', $senha) === 1;", nil,
		[]change{
			{"método novo", false, edit("app/Senha.php", "    public function", "    public function hash(string $s): string\n    {\n        return password_hash($s, PASSWORD_ARGON2ID);\n    }\n\n    public function")},
			{"em uma linha", false, edit("app/Senha.php", "\n            && preg_match('/[0-9]/'", " && preg_match('/[0-9]/'")},
			{"aspas duplas", false, all(edit("app/Senha.php", "'/[0-9]/'", "\"/[0-9]/\""), edit("app/Senha.php", "'/[A-Z]/'", "\"/[A-Z]/\""))},
			{"namespace", false, edit("app/Senha.php", "<?php\n", "<?php\nnamespace App;\n")},
			{"pasta renomeada", false, move("app/Senha.php", "src/Seguranca/Senha.php")},
			{"tamanho mudou", true, edit("app/Senha.php", ">= 12", ">= 8")},
			{"sem maiúscula", true, edit("app/Senha.php", "\n            && preg_match('/[A-Z]/', $senha) === 1", "")},
			{"exige símbolo", true, edit("app/Senha.php", "=== 1;", "=== 1\n            && preg_match('/[^a-z0-9]/i', $senha) === 1;")},
			{"número deixou de valer", true, edit("app/Senha.php", "[0-9]", "[a-z]")},
			{"sempre aceita", true, edit("app/Senha.php", "return strlen($senha) >= 12\n            && preg_match('/[0-9]/', $senha) === 1\n            && preg_match('/[A-Z]/', $senha) === 1;", "return true;")},
		}},
	{"cancelamento em Ruby", "app/models/assinatura.rb",
		"class Assinatura < ApplicationRecord\n  PRAZO_ARREPENDIMENTO = 7.days\n\n  def cancelar!\n    reembolsar! if created_at > PRAZO_ARREPENDIMENTO.ago\n    update!(status: 'cancelada', cancelada_em: Time.current)\n  end\nend\n",
		"PRAZO_ARREPENDIMENTO = 7.days", tree{"spec/assinatura_spec.rb": "it 'reembolsa' do\n  PRAZO_ARREPENDIMENTO = 7.days\nend\n"},
		[]change{
			{"método novo", false, edit("app/models/assinatura.rb", "  def cancelar!", "  def ativa?\n    status == 'ativa'\n  end\n\n  def cancelar!")},
			{"associação nova", false, edit("app/models/assinatura.rb", "  PRAZO", "  belongs_to :cliente\n  PRAZO")},
			{"movido para concern", false, all(edit("app/models/assinatura.rb", "  PRAZO_ARREPENDIMENTO = 7.days\n", "  include Cancelavel\n"), put("app/models/concerns/cancelavel.rb", "module Cancelavel\n  PRAZO_ARREPENDIMENTO = 7.days\nend\n"))},
			{"congelado", false, edit("app/models/assinatura.rb", "7.days", "7.days.freeze")},
			{"arquivo renomeado", false, move("app/models/assinatura.rb", "app/models/plano.rb")},
			{"prazo mudou", true, edit("app/models/assinatura.rb", "7.days", "30.days")},
			{"prazo mudou e o teste mexeu em outra linha", true, all(edit("app/models/assinatura.rb", "7.days", "14.days"), edit("spec/assinatura_spec.rb", "reembolsa", "devolve"))},
			{"unidade mudou", true, edit("app/models/assinatura.rb", "7.days", "7.weeks")},
			{"modelo apagado", true, remove("app/models/assinatura.rb")},
			{"constante apagada", true, edit("app/models/assinatura.rb", "  PRAZO_ARREPENDIMENTO = 7.days\n", "")},
		}},
	{"cálculo longo em TypeScript", "src/comissao.ts",
		"export function comissao(v: Venda): number {\n  const base = v.total - v.frete - v.impostos\n  if (base <= 0) return 0\n  const taxa = v.canal === 'parceiro' ? 0.12 : 0.08\n  const bonus = v.meta >= 1 ? base * 0.01 : 0\n  return Math.round((base * taxa + bonus) * 100) / 100\n}\n",
		"const base = v.total - v.frete - v.impostos\n  if (base <= 0) return 0\n  const taxa = v.canal === 'parceiro' ? 0.12 : 0.08\n  const bonus = v.meta >= 1 ? base * 0.01 : 0\n  return Math.round((base * taxa + bonus) * 100) / 100", nil,
		[]change{
			{"função nova no arquivo", false, edit("src/comissao.ts", "export function comissao", "export const versao = 2\n\nexport function comissao")},
			{"log dentro do trecho", false, edit("src/comissao.ts", "  const taxa", "  console.debug('base', base)\n  const taxa")},
			{"formatador quebrou linhas", false, edit("src/comissao.ts", "v.canal === 'parceiro' ? 0.12 : 0.08", "v.canal === \"parceiro\"\n    ? 0.12\n    : 0.08;")},
			{"extraída para outro arquivo", false, all(move("src/comissao.ts", "src/regras/comissao.ts"), put("src/comissao.ts", "export { comissao } from './regras/comissao'\n"))},
			{"comentários", false, edit("src/comissao.ts", "  const bonus", "  // bônus de meta\n  const bonus")},
			{"taxa mudou", true, edit("src/comissao.ts", "0.12", "0.10")},
			{"canal trocado", true, edit("src/comissao.ts", "'parceiro'", "'afiliado'")},
			{"frete entrou na base", true, edit("src/comissao.ts", " - v.frete", "")},
			{"bônus removido", true, all(edit("src/comissao.ts", "  const bonus = v.meta >= 1 ? base * 0.01 : 0\n", ""), edit("src/comissao.ts", " + bonus", ""))},
			{"meta mudou e uma cópia antiga ficou", true, all(put("src/comissao.bak.ts", "export function comissao(v: Venda): number {\n  const base = v.total - v.frete - v.impostos\n  if (base <= 0) return 0\n  const taxa = v.canal === 'parceiro' ? 0.12 : 0.08\n  const bonus = v.meta >= 1 ? base * 0.01 : 0\n  return Math.round((base * taxa + bonus) * 100) / 100\n}\n"), edit("src/comissao.ts", "v.meta >= 1", "v.meta >= 1.2"))},
		}},
}

// Critério do M4: menos de 10% de alerta falso em 100 mudanças rotuladas. Vale para as duas leituras: dos alertas dados e das
// mudanças inofensivas. Mudança de regra que passa em silêncio é pior que alerta falso, então nenhuma destas pode passar.
func TestLabelledChanges(t *testing.T) {
	var harmless, harmful, wrong, missed int
	for _, s := range subjects {
		before := tree{s.path: s.text, "README.md": "# Projeto\n"}
		if s.path == "auth/login.py" {
			before["tests/test_login.py"] = "antigo = True\nMAX_TENTATIVAS = 5\nBLOQUEIO_SEGUNDOS = 15 * 60\n"
		}
		maps.Copy(before, s.extra)
		a := New(s.path, Normalize(s.snippet))
		edge := Parse(s.text).Edge(a)
		a.Edge = &edge
		if m := locate(a, before, before); m.State != OK || Weak(a.Snippet) {
			t.Fatalf("%s: o trecho original não casa: %+v", s.name, m)
		}
		for _, c := range s.changes {
			now := maps.Clone(before)
			c.apply(now)
			m := locate(a, before, now)
			alerted := m.State == Changed || m.State == Missing
			if c.alert {
				harmful++
			} else {
				harmless++
			}
			switch {
			case alerted && !c.alert:
				wrong++
				t.Logf("alerta falso: %s, %s (%s)", s.name, c.name, m.State)
			case !alerted && c.alert:
				missed++
				t.Errorf("passou em silêncio: %s, %s (%s em %s)", s.name, c.name, m.State, m.Path)
			}
		}
	}
	alerts := harmful - missed + wrong
	t.Logf("%d mudanças: %d inofensivas, %d de regra; %d alertas, %d falsos, %d perdidas", harmless+harmful, harmless, harmful, alerts, wrong, missed)
	if harmless+harmful != 100 {
		t.Errorf("são %d mudanças, não 100", harmless+harmful)
	}
	if float64(wrong) >= 0.10*float64(harmless) || float64(wrong) >= 0.10*float64(alerts) {
		t.Errorf("%d alertas falsos: 10%% ou mais", wrong)
	}
}
