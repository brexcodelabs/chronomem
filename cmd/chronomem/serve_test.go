package main

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
)

func TestNewWorkerChoosesProvider(t *testing.T) {
	dir := t.TempDir()
	key, empty := filepath.Join(dir, "chave"), filepath.Join(dir, "vazio")
	for path, text := range map[string]string{key: "chave-de-teste", empty: ""} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	missing := filepath.Join(dir, "ainda-nao-existe")
	for name, c := range map[string]struct {
		openRouter, claude string
		on, fails          bool
	}{
		"nenhuma":                      {},
		"arquivo por criar":            {claude: missing},
		"só Claude":                    {claude: key, on: true},
		"só OpenRouter":                {openRouter: key, on: true},
		"as duas":                      {openRouter: key, claude: key, fails: true},
		"arquivo vazio":                {claude: empty, fails: true},
		"Claude com a outra por criar": {openRouter: missing, claude: key, on: true},
	} {
		env := map[string]string{"CHRONOMEM_OPENROUTER_KEY_FILE": c.openRouter, "CHRONOMEM_ANTHROPIC_KEY_FILE": c.claude}
		w, err := newWorker(nil, func(name string) string { return env[name] }, slog.New(slog.NewTextHandler(io.Discard, nil)))
		if (w != nil) != c.on || (err != nil) != c.fails {
			t.Errorf("%s: ligado %v, erro %v", name, w != nil, err)
		}
	}
}
