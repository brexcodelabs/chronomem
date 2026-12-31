package project

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCleanPath(t *testing.T) {
	for raw, want := range map[string]string{
		"/work/api/":           "/work/api",
		"/work/api/../web":     "/work/web",
		`C:\Work\api\`:         "c:/Work/api",
		"/work/pasta com nome": "/work/pasta com nome",
		"work/api":             "",
		"":                     "",
		"/work/\x00api":        "",
	} {
		got, err := CleanPath(raw)
		if got != want || (err != nil) != (want == "") {
			t.Errorf("CleanPath(%q) = %q, %v; esperado %q", raw, got, err, want)
		}
	}
}

func TestRegistrable(t *testing.T) {
	for _, refused := range []string{"/", "c:/", "/home/ana", "/home", "/Users/ana", "c:/Users/ana", "/root", "/tmp",
		"/tmp/x", "/private/var/folders/ab/T", "c:/Users/ana/AppData/Local/Temp/x", "/home/ana/Downloads"} {
		if Registrable(refused) == nil {
			t.Errorf("%s deveria ser recusado", refused)
		}
	}
	for _, accepted := range []string{"/home/ana/api", "/root/api", "/work", "c:/Work", "/srv/tmp-tools"} {
		if err := Registrable(accepted); err != nil {
			t.Errorf("%s deveria ser aceito: %v", accepted, err)
		}
	}
}

func TestNormalizeRemote(t *testing.T) {
	const want = "github.com/acme/loja"
	for _, raw := range []string{"git@github.com:acme/loja.git", "https://github.com/Acme/loja", "ssh://git@github.com:22/acme/loja.git",
		"https://usuario:segredo@github.com/acme/loja.git/"} {
		if got := NormalizeRemote(raw); got != want {
			t.Errorf("NormalizeRemote(%q) = %q", raw, got)
		}
	}
	for _, raw := range []string{"", "/srv/git/loja.git", "file:///srv/git/loja.git", `C:\git\loja`, "../loja"} {
		if got := NormalizeRemote(raw); got != "" {
			t.Errorf("NormalizeRemote(%q) = %q, esperado vazio", raw, got)
		}
	}
}

func TestFindAnchorWalksUp(t *testing.T) {
	root := t.TempDir()
	deep := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(deep, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, dir, err := FindAnchor(deep); err != nil || dir != "" {
		t.Fatalf("sem âncora: %q, %v", dir, err)
	}
	body := `{"project":"0197f5a0-0000-7000-8000-000000000001","module":"api"}`
	if err := os.WriteFile(filepath.Join(root, AnchorFile), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if anchor, dir, err := FindAnchor(deep); err != nil || dir != root || anchor.Module != "api" {
		t.Fatalf("âncora = %+v em %q, %v", anchor, dir, err)
	}
	if err := os.WriteFile(filepath.Join(root, AnchorFile), []byte(`{"project":"loja","module":"api"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := FindAnchor(deep); err == nil {
		t.Fatal("âncora por nome deveria ser recusada")
	}
}
