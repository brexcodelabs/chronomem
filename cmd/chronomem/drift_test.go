package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/brexcodelabs/chronomem/extractor"
	"github.com/brexcodelabs/chronomem/internal/store"
)

const (
	fineCode = "export function multa(valor: number) {\n  if (valor < 100) return 0\n  return Math.round(valor * 0.02 * 100) / 100\n}\n"
	fineRule = "Multa de 2% a partir de R$ 100."
)

// laptop é uma máquina com um agente ligado ao servidor.
type laptop struct {
	t            *testing.T
	config, work string
	turn         int
}

func newLaptop(t *testing.T, st *store.Store, url, machine, work string) *laptop {
	t.Helper()
	token, _, err := st.CreateToken(t.Context(), machine, "claude_code", false)
	if err != nil {
		t.Fatal(err)
	}
	l := &laptop{t: t, config: t.TempDir(), work: work}
	if _, err := execute(t, l.config, token+"\n", "login", "--url", url, "--agent", "claude-code"); err != nil {
		t.Fatal(err)
	}
	return l
}

func (l *laptop) hook(kind string) string {
	l.t.Helper()
	in := fmt.Sprintf(`{"session_id":"s","prompt_id":"t%d","cwd":%q,"prompt":"a multa vale a partir de 100, senha Tr0ub4dor","last_assistant_message":"ok"}`, l.turn, l.work)
	out, err := execute(l.t, l.config, in, "hook", "claude-code", kind)
	if err != nil {
		l.t.Fatal(err)
	}
	log, _ := os.ReadFile(filepath.Join(l.config, "chronomem", "hook.log"))
	if strings.Contains(string(log), `"level":"ERROR"`) {
		l.t.Fatalf("erro no hook:\n%s", log)
	}
	return out
}

func (l *laptop) write(rel, text string) {
	l.t.Helper()
	file := filepath.Join(l.work, rel)
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		l.t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		l.t.Fatal(err)
	}
}

// start abre uma sessão e diz se a regra veio e se há alerta de drift.
func (l *laptop) start(when string, drift bool) {
	l.t.Helper()
	out := l.hook("session-start")
	if !strings.Contains(out, fineRule) {
		l.t.Fatalf("%s: a regra se perdeu: %s", when, out)
	}
	if strings.Contains(out, "DRIFT") != drift {
		l.t.Fatalf("%s: alerta = %v, esperado %v\n%s", when, !drift, drift, out)
	}
}

// extract faz o papel do worker, com a resposta do modelo pronta.
func extract(t *testing.T, st *store.Store) {
	t.Helper()
	job, err := st.ClaimEpisode(t.Context())
	if err != nil || job == nil {
		t.Fatalf("episódio = %v, %v", job, err)
	}
	answer, err := json.Marshal(extractor.Extraction{Items: []extractor.Item{{Op: "ADD", Kind: "BUSINESS_RULE", TopicKey: "cobranca.multa_minima",
		SingleValue: true, Scope: "project", Title: "Multa a partir de R$ 100", Body: fineRule, Confidence: 0.9,
		Evidence: []extractor.Evidence{{Source: "pedido", Quote: "a multa vale a partir de 100"}},
		Anchors: []extractor.Anchor{{Path: "src/multa.ts", Snippet: "if (valor < 100) return 0\n  return Math.round(valor * 0.02 * 100) / 100"},
			{Path: "src/multa.ts", Snippet: "}"}, {Path: "src/inventado.ts", Snippet: "if (valor < 100) return 0"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := extractor.Decode(string(answer))
	if err != nil {
		t.Fatal(err)
	}
	kept, dropped := extractor.Verify(raw, job.Episode)
	if len(dropped) > 0 {
		t.Fatal(dropped)
	}
	if err := st.ApplyExtraction(t.Context(), job, kept, ""); err != nil {
		t.Fatal(err)
	}
}

func text(t *testing.T, owner *pgx.Conn, sql string) string {
	t.Helper()
	var out string
	if err := owner.QueryRow(context.Background(), sql).Scan(&out); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return out
}

// Critério do M4, com hooks, servidor e banco de verdade, em uma pasta sem Git e sem .chronomem.json.
func TestDriftWithoutGit(t *testing.T) {
	srv, st, owner, dsn := startServer(t)
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	parent, err := os.MkdirTemp(home, "chronomem-teste-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(parent) })
	const anchors = `SELECT string_agg(rel_path || ':' || state, ' ') FROM code_anchors`
	const doubt = `SELECT needs_review::text FROM memory_items WHERE status = 'active' AND upper_inf(recorded_during)`

	a := newLaptop(t, st, srv.URL, "notebook", filepath.Join(parent, "loja"))
	for i := range 6 {
		a.write(fmt.Sprintf("src/tela%d.ts", i), fmt.Sprintf("export const tela%d = %d\n", i, i))
	}
	a.hook("session-start")
	a.hook("prompt")
	a.write("src/multa.ts", fineCode)
	a.hook("turn-end")
	extract(t, st)
	pending, err := st.Proposals(t.Context())
	if err != nil || len(pending) != 1 {
		t.Fatalf("propostas = %v, %v", pending, err)
	}
	if err := st.Approve(t.Context(), pending[0].ID, time.Time{}, false); err != nil {
		t.Fatal(err)
	}
	if got := text(t, owner, anchors); got != "src/multa.ts:ok" {
		t.Fatalf("âncoras = %s", got)
	}
	a.start("depois de aprovar", false)

	a.write("src/multa.ts", "// cobrança\n"+strings.ReplaceAll(fineCode, "\n  ", "\n\t"))
	a.start("reformatado", false)
	if err := os.Rename(filepath.Join(a.work, "src"), filepath.Join(a.work, "app")); err != nil {
		t.Fatal(err)
	}
	a.start("pasta interna renomeada", false)
	if got := text(t, owner, anchors); got != "app/multa.ts:moved" {
		t.Errorf("caminho não seguiu a pasta: %s", got)
	}

	// Outra máquina, com o código de antes da regra: não pode acusar nem apagar o alerta de ninguém.
	b := newLaptop(t, st, srv.URL, "desktop", filepath.Join(parent, "atrasada"))
	b.write("app/outra.ts", "export const x = 1\n")
	if _, err := owner.Exec(t.Context(), `INSERT INTO module_paths (machine_id, abs_path, module_id, linked_by)
		SELECT m.id, $1, pm.id, 'user' FROM machines m, project_modules pm WHERE m.label = 'desktop'`, b.work); err != nil {
		t.Fatal(err)
	}
	b.start("checkout atrasado", false)

	changed := strings.Replace(fineCode, "0.02", "0.05", 1)
	a.write("app/multa.ts", changed)
	a.start("taxa mudou", true)
	a.start("sessão seguinte", true)
	if got := text(t, owner, anchors) + " " + text(t, owner, doubt); got != "app/multa.ts:changed true" {
		t.Errorf("depois da mudança: %s", got)
	}
	b.start("a outra máquina recebe o alerta", true)
	a.write("app/multa.ts", fineCode)
	a.start("mudança desfeita", false)
	if got := text(t, owner, doubt); got != "false" {
		t.Error("a dúvida ficou depois de desfazer")
	}
	b.start("a outra máquina também", false)

	a.write("app/multa.ts", changed)
	a.start("mudou de novo", true)
	active, err := st.ActiveItems(t.Context())
	if err != nil || len(active) != 1 || len(active[0].Drift) != 1 || active[0].Drift[0].Now == nil || !strings.Contains(*active[0].Drift[0].Now, "0 . 05") {
		t.Fatalf("painel = %+v, %v", active, err)
	}
	if err := st.Reanchor(t.Context(), active[0].ID); err != nil {
		t.Fatal(err)
	}
	a.start("ainda vale", false)
	if got := text(t, owner, anchors) + " " + text(t, owner, doubt); got != "app/multa.ts:ok false" {
		t.Errorf("depois de reancorar: %s", got)
	}

	renamed := filepath.Join(parent, "loja-nova")
	if err := os.Rename(a.work, renamed); err != nil {
		t.Fatal(err)
	}
	a.work = renamed
	a.start("pasta do projeto renomeada", false)
	if got := text(t, owner, `SELECT count(*)::text FROM projects`); got != "1" {
		t.Errorf("a pasta renomeada criou outro projeto: %s", got)
	}
	again := filepath.Join(parent, "loja-final")
	if err := os.Rename(a.work, again); err != nil {
		t.Fatal(err)
	}
	a.work = again
	a.start("renomeada de novo", false)

	if err := os.Remove(filepath.Join(a.work, "app/multa.ts")); err != nil {
		t.Fatal(err)
	}
	a.start("código apagado", true)
	if got := text(t, owner, anchors); got != "app/multa.ts:missing" {
		t.Errorf("depois de apagar: %s", got)
	}

	purgeEverything(t, owner, dsn, a)
}

func purgeEverything(t *testing.T, owner *pgx.Conn, dsn string, a *laptop) {
	t.Helper()
	target, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	password, _ := target.User.Password()
	secret := filepath.Join(t.TempDir(), "senha")
	if err := os.WriteFile(secret, []byte(password), 0o600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"CHRONOMEM_DB_HOST": target.Hostname(), "CHRONOMEM_DB_PORT": target.Port(), "CHRONOMEM_DB_USER": target.User.Username(),
		"CHRONOMEM_DB_NAME": strings.TrimPrefix(target.Path, "/"), "CHRONOMEM_DB_PASSWORD_FILE": secret}
	command := func(stdin string, args ...string) (string, error) {
		var out strings.Builder
		getenv := func(name string) string { return env[name] }
		err := run(t.Context(), append([]string{"purge"}, args...), getenv, strings.NewReader(stdin), &out)
		return out.String(), err
	}
	const leaked = `SELECT (SELECT count(*) FROM episodes WHERE strpos(user_intent || diff || assistant_final, 'Tr0ub4dor') > 0) || ' ' ||
		(SELECT count(*) FROM memory_items) || ' ' || (SELECT count(*) FROM item_evidence) || ' ' || (SELECT count(*) FROM code_anchors) || ' ' ||
		(SELECT count(*) FROM topics) || ' ' || (SELECT count(*) FROM episodes)`
	found, err := command("Tr0ub4dor\n", "--find")
	if err != nil || strings.Count(found, "\n") != 1 {
		t.Fatalf("procura = %q, %v", found, err)
	}
	id := strings.Fields(found)[0]
	before := text(t, owner, leaked)
	if out, err := command("", id); err != nil || !strings.Contains(out, "Nada foi apagado") || !strings.Contains(out, "[1] só existia") {
		t.Errorf("ensaio = %q, %v", out, err)
	}
	if got := text(t, owner, leaked); got != before {
		t.Errorf("o ensaio apagou: %s, antes %s", got, before)
	}
	if out, err := command("", "--confirm", id); err != nil || !strings.Contains(out, "restic forget") || !strings.Contains(out, "Troque a credencial") {
		t.Errorf("purge = %q, %v", out, err)
	}
	if got := text(t, owner, leaked); got != "0 0 0 0 0 1" {
		t.Errorf("sobrou no banco: %s", got)
	}
	// O reenvio da máquina do agente não pode trazer o texto de volta.
	if _, err := execute(t, a.config, "", "spool", "replay"); err != nil {
		t.Fatal(err)
	}
	if got := text(t, owner, leaked); got != "0 0 0 0 0 1" {
		t.Errorf("o reenvio trouxe de volta: %s", got)
	}
	for _, args := range [][]string{{}, {"nao-e-id"}, {"00000000-0000-0000-0000-000000000000"}, {"--find", "--confirm"}} {
		if out, err := command("abc", args...); err == nil {
			t.Errorf("%v deveria falhar: %q", args, out)
		}
	}
}
