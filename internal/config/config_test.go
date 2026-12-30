package config

import (
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"testing"
)

func TestDatabaseURLEscapesPassword(t *testing.T) {
	file := filepath.Join(t.TempDir(), "db_password")
	if err := os.WriteFile(file, []byte("p@ss/w:rd#1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"CHRONOMEM_DB_HOST": "db", "CHRONOMEM_DB_PASSWORD_FILE": file}
	raw, err := DatabaseURL(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if password, _ := u.User.Password(); password != "p@ss/w:rd#1" || u.Host != "db:5432" || u.Path != "/chronomem" {
		t.Fatalf("endereço errado: host %s, caminho %s", u.Host, u.Path)
	}
}

func TestMissingAndEmptySecret(t *testing.T) {
	if _, err := DatabaseURL(func(string) string { return "" }); !errors.Is(err, ErrNotSet) {
		t.Fatalf("esperado ErrNotSet, veio %v", err)
	}
	file := filepath.Join(t.TempDir(), "vazio")
	if err := os.WriteFile(file, []byte(" \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Secret(func(string) string { return file }, "CHRONOMEM_OPENROUTER_KEY_FILE"); err == nil || errors.Is(err, ErrNotSet) {
		t.Fatalf("arquivo vazio deveria falhar: %v", err)
	}
}
