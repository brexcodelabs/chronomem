package hook

import (
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/brexcodelabs/chronomem/internal/anchor"
	"github.com/brexcodelabs/chronomem/internal/client"
	"github.com/brexcodelabs/chronomem/internal/snapshot"
)

// Um git pull grande com muitas âncoras precisa caber no prazo do início da sessão.
func TestAnchorsManyChangedFiles(t *testing.T) {
	const files, watched = 3000, 200
	store := snapshot.NewStore(filepath.Join(t.TempDir(), "blobs"))
	root := t.TempDir()
	body := func(i, version int) string {
		return fmt.Sprintf("export function f%d(valor: number) {\n  if (valor < %d) return 0\n  return valor * %d\n}\n%s", i, i, version,
			strings.Repeat(fmt.Sprintf("const linha%d = chamar(%d, 'texto')\n", version, i), 60))
	}
	write := func(version int) *snapshot.Manifest {
		for i := range files {
			if err := snapshot.WriteFile(filepath.Join(root, fmt.Sprintf("src/f%d.ts", i)), []byte(body(i, version)), false); err != nil {
				t.Fatal(err)
			}
		}
		m, err := store.Scan(t.Context(), root, nil)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	before, now := write(1), write(2)
	set := &fileSet{store: store, parsed: map[string]*anchor.File{}}
	start, changed := time.Now(), 0
	for i := range watched {
		w := client.WatchedAnchor{ID: fmt.Sprint(i), Path: fmt.Sprintf("src/f%d.ts", i), Mine: true,
			Snippet: anchor.Normalize(fmt.Sprintf("if (valor < %d) return 0\n  return valor * 1", i))}
		got, err := set.locate(t.Context(), w, sighting{State: anchor.OK, Path: w.Path, Seen: true}, true, before, now)
		if err != nil {
			t.Fatal(err)
		}
		if got.State == anchor.Changed {
			changed++
		}
	}
	took := time.Since(start)
	t.Logf("%d âncoras em %d arquivos alterados: %v", watched, files, took)
	if changed != watched {
		t.Errorf("%d mudanças vistas, esperado %d", changed, watched)
	}
	// O detector de corrida deixa o código várias vezes mais lento; o tempo é cobrado na execução sem ele.
	if !raceEnabled && took > 1500*time.Millisecond {
		t.Errorf("demorou %v", took)
	}
}

func TestPartialScanNeverAlerts(t *testing.T) {
	r := newRunner(t.TempDir(), client.Credentials{}, slog.New(slog.DiscardHandler))
	place := client.Place{Anchors: []client.WatchedAnchor{{ID: "a", Path: "a.ts", Snippet: "taxa = 2", Mine: true}}}
	if changed, err := r.checkAnchors(t.Context(), "codex", "/x", place, &snapshot.Manifest{Partial: true}); changed || err != nil {
		t.Errorf("leitura incompleta virou alerta: %v, %v", changed, err)
	}
}

// Aceito como referência, um trecho mascarado nunca mais bateria com o arquivo.
func TestAnchorWithSecretSendsNoSnippet(t *testing.T) {
	store, root := snapshot.NewStore(filepath.Join(t.TempDir(), "blobs")), t.TempDir()
	write := func(body string) *snapshot.Manifest {
		if err := snapshot.WriteFile(filepath.Join(root, "a.ts"), []byte(body), false); err != nil {
			t.Fatal(err)
		}
		m, err := store.Scan(t.Context(), root, nil)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	const code = "export function cobrar(valor: number) {\n  if (valor < 100) return 0\n  const total = valor * 2\n  return enviar(total, valor, CHAVE)\n}\n"
	before, now := write(code), write(strings.Replace(code, "CHAVE", "'AKIA"+strings.Repeat("Q7", 8)+"'", 1))
	set := &fileSet{store: store, parsed: map[string]*anchor.File{}}
	w := client.WatchedAnchor{ID: "1", Path: "a.ts", Mine: true, Snippet: anchor.Normalize(code)}
	edge := set.file(before, "a.ts").Edge(anchor.New("a.ts", w.Snippet))
	got, err := set.locate(t.Context(), w, sighting{State: anchor.OK, Path: "a.ts", Edge: &edge, Seen: true}, true, before, now)
	if err != nil || got.State != anchor.Changed || got.Snippet != "" {
		t.Errorf("trecho = %+v, %v", got, err)
	}
}
