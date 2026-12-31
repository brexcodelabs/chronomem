package snapshot

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func write(t *testing.T, root, rel, body string) {
	t.Helper()
	file := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func scan(t *testing.T, s *Store, root string, prev *Manifest) *Manifest {
	t.Helper()
	m, err := s.Scan(t.Context(), root, prev)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func find(changes []Change, path string) Change {
	for _, c := range changes {
		if c.Path == path {
			return c
		}
	}
	return Change{}
}

func TestChangesWithoutGit(t *testing.T) {
	root, s := t.TempDir(), NewStore(t.TempDir())
	write(t, root, "src/multa.ts", "const dias = 5\nif (valor > 100) {\n  aplicar()\n}\n")
	write(t, root, "src/velho.ts", "export const x = 1\n")
	write(t, root, "src/sai.ts", "tchau\n")
	write(t, root, "crlf.txt", "a\nb\n")
	write(t, root, "logo.png", "\x89PNG\x00\x01")
	write(t, root, "node_modules/lib/index.js", "lib")
	write(t, root, ".env", "SENHA=1")
	write(t, root, "src/credentialsService.ts", "ok\n")
	before := scan(t, s, root, nil)
	for _, p := range []string{"node_modules/lib/index.js", ".env"} {
		if _, ok := before.Files[p]; ok {
			t.Errorf("%s não deveria entrar", p)
		}
	}
	if _, ok := before.Files["src/credentialsService.ts"]; !ok {
		t.Error("código com credentials no nome ficou de fora")
	}

	write(t, root, "src/multa.ts", "const dias = 5\nif (valor >= 100) {\n  aplicar()\n}\n")
	if err := os.Rename(filepath.Join(root, "src/velho.ts"), filepath.Join(root, "src/novo.ts")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, "src/sai.ts")); err != nil {
		t.Fatal(err)
	}
	write(t, root, "crlf.txt", "a\r\nb\r\n")
	write(t, root, "logo.png", "\x89PNG\x00\x02\x03")
	write(t, root, "src/criado.ts", "novo\n")

	changes := s.Diff(before, scan(t, s, root, before))
	var got []string
	for _, c := range changes {
		got = append(got, c.Status+" "+c.Path)
	}
	want := []string{"modified logo.png", "added src/criado.ts", "modified src/multa.ts", "renamed src/novo.ts", "deleted src/sai.ts"}
	if !slices.Equal(got, want) {
		t.Fatalf("mudanças = %q", got)
	}
	multa := find(changes, "src/multa.ts")
	if multa.Diff != "--- a/src/multa.ts\n+++ b/src/multa.ts\n@@ -1,4 +1,4 @@\n const dias = 5\n-if (valor > 100) {\n+if (valor >= 100) {\n   aplicar()\n }\n" {
		t.Errorf("diff:\n%s", multa.Diff)
	}
	if find(changes, "src/novo.ts").From != "src/velho.ts" || find(changes, "logo.png").Known {
		t.Error("renomeação ou binário errados")
	}
}

// Mesmo tamanho e mesma data logo depois da leitura: só o hash revela a mudança.
func TestSameSizeAndTimeIsDetected(t *testing.T) {
	root, s := t.TempDir(), NewStore(t.TempDir())
	write(t, root, "a.txt", "valor 100")
	file := filepath.Join(root, "a.txt")
	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	before := scan(t, s, root, nil)
	write(t, root, "a.txt", "valor 200")
	if err := os.Chtimes(file, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if changes := s.Diff(before, scan(t, s, root, before)); len(changes) != 1 {
		t.Fatalf("mudanças = %+v", changes)
	}
}

func TestPartialScanContinuesLater(t *testing.T) {
	root, s := t.TempDir(), NewStore(t.TempDir())
	if out, err := exec.Command("git", "-C", root, "init", "-q").CombinedOutput(); err != nil {
		t.Skipf("sem git: %s", out)
	}
	write(t, root, "a.txt", "um\n")
	full := scan(t, s, root, nil)
	unread := &Manifest{Partial: true, Files: map[string]Entry{"a.txt": {Size: full.Files["a.txt"].Size, MTime: full.Files["a.txt"].MTime}}}
	if changes := s.Diff(unread, scan(t, s, root, unread)); len(changes) != 0 {
		t.Errorf("arquivo não lido virou mudança: %+v", changes)
	}
	write(t, root, "a.txt", "um\ndois\n")
	write(t, root, "b.txt", "novo\n")
	changes := s.Diff(unread, scan(t, s, root, unread))
	if len(changes) != 2 || changes[0].Known || len(changes[0].Added) != 2 || changes[1].Status != "added" {
		t.Errorf("mudanças = %+v", changes)
	}
}

func TestExpiredDeadlineFails(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	root := t.TempDir()
	write(t, root, "a.txt", "x")
	if _, err := NewStore(t.TempDir()).Scan(ctx, root, nil); err == nil {
		t.Fatal("prazo vencido na listagem deveria falhar")
	}
}

func TestGitignoreIsRespected(t *testing.T) {
	root, s := t.TempDir(), NewStore(t.TempDir())
	if out, err := exec.Command("git", "-C", root, "init", "-q").CombinedOutput(); err != nil {
		t.Skipf("sem git: %s", out)
	}
	write(t, root, ".gitignore", "segredo/\n")
	write(t, root, "segredo/x.txt", "x")
	write(t, root, "ação.txt", "x")
	m := scan(t, s, root, nil)
	if _, ok := m.Files["ação.txt"]; !ok || len(m.Files) != 2 {
		t.Errorf("arquivos = %v", sortedKeys(m.Files))
	}
}

func TestGitignoreOfTheParentRepository(t *testing.T) {
	root, s := t.TempDir(), NewStore(t.TempDir())
	if out, err := exec.Command("git", "-C", root, "init", "-q").CombinedOutput(); err != nil {
		t.Skipf("sem git: %s", out)
	}
	write(t, root, ".gitignore", "*.segredo\n")
	write(t, root, "sub/chave.segredo", "x")
	write(t, root, "sub/a.txt", "x")
	m := scan(t, s, filepath.Join(root, "sub"), nil)
	if _, ok := m.Files["a.txt"]; !ok || len(m.Files) != 1 {
		t.Errorf("arquivos = %v", sortedKeys(m.Files))
	}
	write(t, root, ".git/HEAD", "estragado")
	if m, err := s.Scan(t.Context(), filepath.Join(root, "sub"), nil); err == nil {
		t.Errorf("sem o Git, leu a pasta sem o .gitignore: %v", sortedKeys(m.Files))
	}
}

func TestManifestAndCollect(t *testing.T) {
	root, dir := t.TempDir(), t.TempDir()
	s := NewStore(dir)
	write(t, root, "a.txt", "fica\n")
	keep := scan(t, s, root, nil)
	write(t, root, "a.txt", "sai\n")
	drop := scan(t, s, root, keep)
	file := filepath.Join(t.TempDir(), "m.gz")
	if err := keep.Save(file); err != nil {
		t.Fatal(err)
	}
	loaded := Load(file)
	if loaded == nil || loaded.Files["a.txt"] != keep.Files["a.txt"] {
		t.Fatalf("manifesto = %+v", loaded)
	}
	if err := s.Collect([]*Manifest{loaded}, time.Now().Add(48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if text, ok := s.Text(keep.Files["a.txt"]); !ok || text != "fica\n" {
		t.Error("conteúdo em uso foi apagado")
	}
	if _, ok := s.Text(drop.Files["a.txt"]); ok {
		t.Error("conteúdo sem uso ficou")
	}
}

// O diff precisa reconstruir os dois lados para qualquer entrada.
func TestCompareRebuildsBothSides(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	random := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = string(rune('a' + rng.IntN(4)))
		}
		return out
	}
	check := func(a, b []string) {
		var gotA, gotB []string
		for _, e := range compare(a, b) {
			if e.op != '+' {
				gotA = append(gotA, e.line)
			}
			if e.op != '-' {
				gotB = append(gotB, e.line)
			}
		}
		if !slices.Equal(gotA, a) || !slices.Equal(gotB, b) {
			t.Fatalf("a=%v b=%v -> %v %v", a, b, gotA, gotB)
		}
	}
	for range 3000 {
		check(random(rng.IntN(15)), random(rng.IntN(15)))
	}
	var a, b []string
	for i := range 4000 {
		a, b = append(a, fmt.Sprint("a", i)), append(b, fmt.Sprint("b", i))
	}
	check(a, b)
}

// Confere os cabeçalhos dos trechos com a ferramenta patch, quando ela existe.
func TestUnifiedAppliesWithPatch(t *testing.T) {
	if _, err := exec.LookPath("patch"); err != nil {
		t.Skip("sem patch")
	}
	var old []string
	for i := range 60 {
		old = append(old, fmt.Sprintf("linha %d", i))
	}
	changed := slices.Clone(old)
	changed[3], changed[30] = "trocada", "outra"
	changed = slices.Delete(changed, 10, 12)
	changed = append([]string{"no topo"}, append(changed, "no fim")...)
	dir := t.TempDir()
	write(t, dir, "f.txt", strings.Join(old, "\n")+"\n")
	cmd := exec.Command("patch", "-s", "--fuzz=0", filepath.Join(dir, "f.txt"))
	cmd.Stdin = strings.NewReader(unified("a/f.txt", "b/f.txt", compare(old, changed)))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("patch: %s", out)
	}
	got, err := os.ReadFile(filepath.Join(dir, "f.txt"))
	if err != nil || string(got) != strings.Join(changed, "\n")+"\n" {
		t.Fatalf("resultado diferente: %v", err)
	}
}
