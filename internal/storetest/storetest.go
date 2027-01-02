// Package storetest abre um banco migrado com o papel restrito, como em produção.
package storetest

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/brexcodelabs/chronomem/db"
	"github.com/brexcodelabs/chronomem/internal/dbtest"
	"github.com/brexcodelabs/chronomem/internal/migrate"
	"github.com/brexcodelabs/chronomem/internal/store"
)

type Fixture struct {
	Store   *store.Store
	Owner   *pgx.Conn // dono do banco, só para preparar e conferir dados
	Session store.Session
	ID      store.Identity
	app     *pgx.ConnConfig
	turn    int
}

// Open já deixa um projeto "loja", com um módulo, aberto pelo Codex.
func Open(t testing.TB) *Fixture {
	t.Helper()
	role := fmt.Sprintf("chronomem_app_%d", time.Now().UnixNano())
	dbtest.DropRole(t, role)
	cfg := dbtest.New(t)
	ctx := context.Background()
	f := &Fixture{Owner: dbtest.Connect(t, cfg)}
	if _, err := migrate.Run(ctx, f.Owner, db.Migrations); err != nil {
		t.Fatal(err)
	}
	if err := migrate.EnsureAppRole(ctx, f.Owner, role, "teste"); err != nil {
		t.Fatal(err)
	}
	f.app = cfg.Copy()
	f.app.User, f.app.Password = role, "teste"
	var err error
	if f.Store, err = store.Open(ctx, fmt.Sprintf("postgres://%s:teste@%s:%d/%s", role, cfg.Host, cfg.Port, cfg.Database)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Store.Close)
	token, _, err := f.Store.CreateToken(ctx, "notebook", "codex", false)
	if err != nil {
		t.Fatal(err)
	}
	if f.ID, err = f.Store.Authenticate(ctx, token); err != nil {
		t.Fatal(err)
	}
	if f.Session, err = f.Store.StartSession(ctx, f.ID, "s1", store.Location{Cwd: "/work/loja"}); err != nil {
		t.Fatal(err)
	}
	return f
}

// AppConn abre uma conexão crua com o papel do servidor.
func (f *Fixture) AppConn(t testing.TB) *pgx.Conn { return dbtest.Connect(t, f.app) }

// Turn grava um episódio; cada um acontece um minuto depois do anterior.
func (f *Fixture) Turn(t testing.TB, e store.Episode) string {
	t.Helper()
	f.turn++
	if e.Key == "" {
		e.Key = fmt.Sprintf("%064d", f.turn)
	}
	if e.OccurredAt.IsZero() {
		e.OccurredAt = time.Now().Add(-time.Hour + time.Duration(f.turn)*time.Minute)
	}
	if e.DiffStat == nil {
		e.DiffStat = []byte("{}")
	}
	e.Attribution = "agent"
	id, _, err := f.Store.AddEpisode(context.Background(), f.Session, f.ID, e)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func (f *Fixture) Text(t testing.TB, sql string, args ...any) string { // any: parâmetros do pgx
	t.Helper()
	var out *string
	if err := f.Owner.QueryRow(context.Background(), sql, args...).Scan(&out); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	if out == nil {
		return "NULL"
	}
	return *out
}
