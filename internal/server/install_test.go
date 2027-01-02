package server_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestInstaller(t *testing.T) {
	f := start(t)
	res, err := http.Get(f.url + "/ligar.sh")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	script, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", "-n")
	cmd.Stdin = bytes.NewReader(script)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if s := string(script); strings.Contains(s, "__") || !strings.Contains(s, "/ligar/chronomem") || !strings.Contains(s, "mem_timeline") {
		t.Error("faltou preencher o script")
	}
}

func TestInstallerAntigravity(t *testing.T) {
	f := start(t)
	res, err := http.Get(f.url + "/ligar.sh")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	script, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	home, work := t.TempDir(), t.TempDir()
	write := func(path, body string, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	bin := filepath.Join(home, ".local/bin")
	write(filepath.Join(bin, "agy"), "#!/bin/sh\n", 0o755)
	write(filepath.Join(bin, "chronomem"), "#!/bin/sh\n[ \"$1\" != auth-headers ] || echo '{\"Authorization\":\"Bearer segredo\"}'\n", 0o755)
	mcp, hooks := filepath.Join(home, ".gemini/config/mcp_config.json"), filepath.Join(work, ".agents/hooks.json")
	write(mcp, `{"mcpServers":{"outro":{"command":"x"}}}`, 0o644)
	write(hooks, `{"meu":{"Stop":[{"command":"y"}]}}`, 0o644)
	if out, err := exec.Command("git", "init", "-q", work).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	run := func() (string, error) {
		cmd := exec.Command("bash", "-s", "--", "antigravity")
		cmd.Dir, cmd.Stdin, cmd.Env = work, bytes.NewReader(script), append(os.Environ(), "HOME="+home)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	for range 2 { // rodar de novo não duplica
		if out, err := run(); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
	}
	var gotMCP struct {
		Servers map[string]struct {
			URL     string            `json:"serverUrl"`
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	var gotHooks map[string]map[string]json.RawMessage
	for path, into := range map[string]any{mcp: &gotMCP, hooks: &gotHooks} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, into); err != nil {
			t.Fatal(err)
		}
	}
	if s := gotMCP.Servers["chronomem"]; len(gotMCP.Servers) != 2 || !strings.HasSuffix(s.URL, "/mcp") || s.Headers["Authorization"] != "Bearer segredo" {
		t.Errorf("mcp = %+v", gotMCP)
	}
	if info, err := os.Stat(mcp); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("o arquivo com o código precisa ser só do dono: %v, %v", info, err)
	}
	if len(gotHooks) != 2 || !strings.Contains(string(gotHooks["chronomem"]["PreInvocation"]), "/.local/bin/chronomem hook antigravity prompt") {
		t.Errorf("hooks = %v", gotHooks)
	}
	rule, err := os.ReadFile(filepath.Join(work, ".agents/rules/chronomem.md"))
	if err != nil || !strings.HasPrefix(string(rule), "---\ntrigger: always_on\n---\n") || !strings.Contains(string(rule), "mem_timeline") {
		t.Errorf("regra = %s, %v", rule, err)
	}
	cmd := exec.Command("git", "-C", work, "status", "--porcelain", "-uall")
	if out, err := cmd.CombinedOutput(); err != nil || len(out) != 0 {
		t.Errorf("sobrou arquivo para o Git: %s, %v", out, err)
	}

	write(mcp, "{quebrado", 0o600)
	before, _ := os.ReadFile(hooks)
	if out, err := run(); err == nil || !strings.Contains(out, "nada foi alterado") {
		t.Errorf("JSON quebrado: %v\n%s", err, out)
	}
	if after, _ := os.ReadFile(hooks); !bytes.Equal(before, after) {
		t.Error("mudou os hooks apesar do erro")
	}
}
