package server_test

import (
	"bytes"
	"io"
	"net/http"
	"os/exec"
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
