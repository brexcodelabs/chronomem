package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/brexcodelabs/chronomem/internal/project"
	"github.com/brexcodelabs/chronomem/internal/review"
)

const (
	fakeToken = "cmk_teste"
	projectID = "0197f5a0-0000-7000-8000-000000000001"
)

type call struct {
	route string
	body  map[string]any
}

// fakeServer imita as três rotas usadas pelo cliente e guarda o que recebeu.
func fakeServer(t *testing.T) (*httptest.Server, *[]call) {
	t.Helper()
	calls := &[]call{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+fakeToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		body := map[string]any{}
		_ = json.NewDecoder(r.Body).Decode(&body) // GET não tem corpo
		*calls = append(*calls, call{r.URL.Path, body})
		if r.URL.Path == "/v1/me" {
			_, _ = w.Write([]byte(`{"machine":"notebook","agent":"claude_code","expires_at":"2027-06-01T00:00:00Z"}`))
			return
		}
		_, _ = w.Write([]byte(`{"project_id":"` + projectID + `","project":"loja-2","module":"loja","created":true,"similar_to":"loja"}`))
	}))
	t.Cleanup(srv.Close)
	return srv, calls
}

func execute(t *testing.T, config, stdin string, args ...string) (string, error) {
	t.Helper()
	var out strings.Builder
	getenv := func(name string) string {
		return map[string]string{"XDG_CONFIG_HOME": config, "XDG_STATE_HOME": config}[name]
	}
	err := run(t.Context(), args, getenv, strings.NewReader(stdin), &out)
	return out.String(), err
}

func TestLoginLinkAndHeaders(t *testing.T) {
	srv, calls := fakeServer(t)
	config, work := t.TempDir(), t.TempDir()
	t.Chdir(work)

	if _, err := execute(t, config, "", "auth-headers", "--agent", "claude-code"); err == nil || !strings.Contains(err.Error(), "login") {
		t.Errorf("sem credencial: %v", err)
	}
	if _, err := execute(t, config, "cmk_errado\n", "login", "--url", srv.URL, "--agent", "claude-code"); err == nil {
		t.Error("token recusado pelo servidor foi aceito")
	}
	if _, err := execute(t, config, fakeToken+"\n", "login", "--url", srv.URL, "--agent", "codex"); err == nil {
		t.Error("token de outro agente foi aceito")
	}
	out, err := execute(t, config, fakeToken+"\n", "login", "--url", srv.URL, "--agent", "claude-code")
	if err != nil || strings.Contains(out, fakeToken) {
		t.Fatalf("login: %q, %v", out, err)
	}
	info, err := os.Stat(filepath.Join(config, "chronomem", "credentials"))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("credenciais com modo %v", info.Mode().Perm())
	}
	if out, err = execute(t, config, "", "auth-headers", "--agent", "claude-code"); err != nil || out != `{"Authorization":"Bearer `+fakeToken+`"}`+"\n" {
		t.Errorf("auth-headers: %q, %v", out, err)
	}

	if out, err = execute(t, config, "", "link", "--anchor"); err != nil || !strings.Contains(out, "--project loja") {
		t.Fatalf("link: %q, %v", out, err)
	}
	anchor, _, err := project.FindAnchor(work)
	if err != nil || anchor.Project != projectID || anchor.Module != "loja" {
		t.Errorf("âncora = %+v, %v", anchor, err)
	}
	if _, err = execute(t, config, "", "link", "--anchor", "--project", "loja", "--module", "outro"); err == nil && len(*calls) > 0 {
		if again, _, _ := project.FindAnchor(work); again != anchor {
			t.Error("âncora existente foi substituída")
		}
	}
	last := (*calls)[len(*calls)-1]
	if last.route != "/v1/links" || last.body["project"] != "loja" || last.body["create"] != false {
		t.Errorf("link explícito = %+v", last)
	}
	for _, args := range [][]string{{"link", "--project", "a", "--new", "b"}, {"link", "--module", "x"}, {"link", "sobra"}, {"login", "--url", "http://mem.exemplo.com", "--agent", "codex"}} {
		if _, err := execute(t, config, fakeToken+"\n", args...); err == nil {
			t.Errorf("%v deveria falhar", args)
		}
	}
}

func TestLinkSendsGitWithoutPassword(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("sem git")
	}
	srv, calls := fakeServer(t)
	config, work := t.TempDir(), t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", "https://ana:segredo@github.com/acme/loja.git"}} {
		if out, err := exec.Command("git", append([]string{"-C", work}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	sub := filepath.Join(work, "src")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(sub)
	if _, err := execute(t, config, fakeToken+"\n", "login", "--url", srv.URL, "--agent", "claude-code"); err != nil {
		t.Fatal(err)
	}
	if _, err := execute(t, config, "", "link"); err != nil {
		t.Fatal(err)
	}
	body := (*calls)[len(*calls)-1].body
	if body["git_remote"] != "github.com/acme/loja" || filepath.Base(body["git_root"].(string)) != filepath.Base(work) {
		t.Errorf("corpo = %v", body)
	}
}

// O cliente roda na máquina do usuário e não pode puxar código que fala com o banco.
func TestClientDoesNotImportServer(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", "github.com/brexcodelabs/chronomem/internal/client").CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	for _, forbidden := range []string{"chronomem/internal/store", "chronomem/internal/server", "jackc/pgx"} {
		if strings.Contains(string(out), forbidden) {
			t.Errorf("internal/client depende de %s", forbidden)
		}
	}
}

// O que roda na máquina dos agentes não pode depender do banco nem do extrator.
func TestClientPackagesStayIndependent(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", "../../internal/hook", "../../internal/snapshot", "../../internal/project").CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, name := range []string{"internal/store", "internal/worker", "internal/review", "internal/llm"} {
		if strings.Contains(string(out), "chronomem/"+name+"\n") {
			t.Errorf("o cliente depende de %s", name)
		}
	}
}

func TestReviewKeyCommand(t *testing.T) {
	var out, help strings.Builder
	if err := runReviewKey(nil, strings.NewReader("curta\n"), &out, &help); err == nil || out.Len() > 0 {
		t.Errorf("senha curta: %v, %q", err, out.String())
	}
	if err := runReviewKey(nil, strings.NewReader("uma senha bem longa\n"), &out, &help); err != nil {
		t.Fatal(err)
	}
	if _, err := review.ParseKey(out.String()); err != nil || !strings.Contains(help.String(), "otpauth://totp/") || strings.Contains(out.String(), "otpauth") {
		t.Errorf("%v\n%s", err, help.String())
	}
}
