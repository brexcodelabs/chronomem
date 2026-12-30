// Package dbtest cria bancos descartáveis para os testes; nunca toca em um banco existente.
package dbtest

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// New cria um banco vazio e devolve a configuração de conexão do dono. O banco some no fim do teste.
func New(t testing.TB) *pgx.ConnConfig {
	t.Helper()
	dsn := os.Getenv("CHRONOMEM_TEST_DATABASE_URL")
	if dsn == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("CHRONOMEM_TEST_DATABASE_URL é obrigatória no CI")
		}
		t.Skip("defina CHRONOMEM_TEST_DATABASE_URL para rodar os testes de banco")
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("chronomem_test_%d", time.Now().UnixNano())
	admin(t, dsn, "CREATE DATABASE "+name)
	t.Cleanup(func() { admin(t, dsn, "DROP DATABASE "+name+" WITH (FORCE)") })
	cfg.Database = name
	return cfg
}

// Connect abre uma conexão que fecha antes de o banco ser apagado.
func Connect(t testing.TB, cfg *pgx.ConnConfig) *pgx.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

// DropRole remove o papel depois que o banco do teste já foi apagado; por isso precisa ser chamada antes de New.
func DropRole(t testing.TB, role string) {
	t.Helper()
	dsn := os.Getenv("CHRONOMEM_TEST_DATABASE_URL")
	if dsn != "" {
		t.Cleanup(func() { admin(t, dsn, "DROP ROLE IF EXISTS "+pgx.Identifier{role}.Sanitize()) })
	}
}

func admin(t testing.TB, dsn, sql string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.WithoutCancel(ctx))
	if _, err := conn.Exec(ctx, sql); err != nil {
		t.Errorf("%s: %v", sql, err)
	}
}
