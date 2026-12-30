package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/brexcodelabs/chronomem/db"
	"github.com/brexcodelabs/chronomem/internal/dbtest"
	"github.com/brexcodelabs/chronomem/internal/migrate"
	"github.com/brexcodelabs/chronomem/internal/server"
	"github.com/brexcodelabs/chronomem/internal/store"
)

// startServer sobe o servidor de verdade sobre um banco novo. dsn é o do dono do banco.
func startServer(t *testing.T) (*httptest.Server, *store.Store, *pgx.Conn, string) {
	t.Helper()
	role := fmt.Sprintf("chronomem_app_%d", time.Now().UnixNano())
	dbtest.DropRole(t, role)
	cfg := dbtest.New(t)
	ctx := context.Background()
	owner := dbtest.Connect(t, cfg)
	if _, err := migrate.Run(ctx, owner, db.Migrations); err != nil {
		t.Fatal(err)
	}
	if err := migrate.EnsureAppRole(ctx, owner, role, "teste"); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(ctx, fmt.Sprintf("postgres://%s:teste@%s:%d/%s", role, cfg.Host, cfg.Port, cfg.Database))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	h, err := server.New(st, slog.New(slog.NewTextHandler(io.Discard, nil)), "https://mem.exemplo.com", "teste", nil)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv, st, owner, fmt.Sprintf("postgres://%s:%s@%s:%d/%s", cfg.User, cfg.Password, cfg.Host, cfg.Port, cfg.Database)
}

// Do hook ao banco, com o servidor de verdade: 3 agentes trabalhando ao mesmo tempo, 8 turnos cada,
// com o servidor fora do ar em parte deles. Nenhum turno pode se perder ou se repetir.
func TestHooksToDatabase(t *testing.T) {
	const turns = 8
	srv, st, owner, _ := startServer(t)
	ctx := context.Background()

	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	config := t.TempDir()
	agents := map[string]string{"claude-code": "claude_code", "codex": "codex", "antigravity": "antigravity"}
	for agent, name := range agents {
		token, _, err := st.CreateToken(ctx, "notebook", name, false)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := execute(t, config, token+"\n", "login", "--url", srv.URL, "--agent", agent); err != nil {
			t.Fatal(err)
		}
	}
	credentials := filepath.Join(config, "chronomem", "credentials")
	online, err := os.ReadFile(credentials)
	if err != nil {
		t.Fatal(err)
	}
	setServer := func(url string) {
		// Troca atômica, como o login faz: um hook nunca pode ler o arquivo pela metade.
		if err := errors.Join(os.WriteFile(credentials+".novo", []byte(strings.ReplaceAll(string(online), srv.URL, url)), 0o600),
			os.Rename(credentials+".novo", credentials)); err != nil {
			t.Error(err)
		}
	}

	var wg sync.WaitGroup
	for agent := range agents {
		work, err := os.MkdirTemp(home, "chronomem-teste-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(work) })
		wg.Go(func() {
			send := func(kind string, turn int) {
				in := fmt.Sprintf(`{"session_id":"s","conversationId":"s","prompt_id":"t%[1]d","cwd":%[2]q,"prompt":"pedido %[1]d","lastUserInput":"pedido %[1]d","last_assistant_message":"ok"}`, turn, work)
				if _, err := execute(t, config, in, "hook", agent, kind); err != nil {
					t.Error(err)
				}
			}
			send("session-start", 0)
			for turn := range turns {
				send("prompt", turn)
				if err := os.WriteFile(filepath.Join(work, "a.ts"), fmt.Appendf(nil, "valor(%d)\n", turn), 0o600); err != nil {
					t.Error(err)
				}
				send("turn-end", turn)
			}
		})
	}
	time.Sleep(150 * time.Millisecond)
	setServer("http://127.0.0.1:1")
	time.Sleep(150 * time.Millisecond)
	setServer(srv.URL)
	wg.Wait()
	// O reenvio leva o que ainda esperava e prova que repetir não duplica.
	if _, err := execute(t, config, "", "spool", "replay"); err != nil {
		t.Fatal(err)
	}
	var total, distinct, withDiff int
	if err := owner.QueryRow(ctx, `SELECT count(*), count(DISTINCT (agent, user_intent)), count(*) FILTER (WHERE diff LIKE '%+valor(%') FROM episodes`).
		Scan(&total, &distinct, &withDiff); err != nil {
		t.Fatal(err)
	}
	if want := turns * len(agents); total != want || distinct != want || withDiff != want {
		log, _ := os.ReadFile(filepath.Join(config, "chronomem", "hook.log"))
		out, _ := execute(t, config, "", "spool", "status")
		t.Errorf("gravados %d, distintos %d, com diff %d; esperado %d\n%s\n%s", total, distinct, withDiff, want, out, log)
	}
}
