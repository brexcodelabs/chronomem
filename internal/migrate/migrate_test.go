package migrate

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/brexcodelabs/chronomem/db"
)

const invariantChecks = 23

// freshDB cria um banco descartável; os testes nunca tocam em um banco existente.
func freshDB(t *testing.T, onNotice func(string)) *pgx.Conn {
	t.Helper()
	dsn := os.Getenv("CHRONOMEM_TEST_DATABASE_URL")
	if dsn == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("CHRONOMEM_TEST_DATABASE_URL é obrigatória no CI")
		}
		t.Skip("defina CHRONOMEM_TEST_DATABASE_URL para rodar os testes de banco")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("chronomem_test_%d", time.Now().UnixNano())
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Database = name
	cfg.OnNotice = func(_ *pgconn.PgConn, n *pgconn.Notice) {
		if onNotice != nil && n.Severity == "WARNING" {
			onNotice(n.Message)
		}
	}
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = conn.Close(ctx)
		if _, err := admin.Exec(ctx, "DROP DATABASE "+name+" WITH (FORCE)"); err != nil {
			t.Errorf("remover banco de teste: %v", err)
		}
		_ = admin.Close(ctx)
	})
	return conn
}

func TestRunIsIdempotent(t *testing.T) {
	conn, ctx := freshDB(t, nil), t.Context()
	before, err := Pending(ctx, conn, db.Migrations)
	if err != nil || len(before) != 2 {
		t.Fatalf("pendentes antes = %v, %v", before, err)
	}
	applied, err := Run(ctx, conn, db.Migrations)
	if err != nil || len(applied) != 2 {
		t.Fatalf("primeira execução = %v, %v", applied, err)
	}
	if applied, err = Run(ctx, conn, db.Migrations); err != nil || len(applied) != 0 {
		t.Fatalf("segunda execução = %v, %v", applied, err)
	}
}

func TestRunRejectsEditedUnknownAndBroken(t *testing.T) {
	conn, ctx := freshDB(t, nil), t.Context()
	file := func(sql string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(sql)} }
	files := fstest.MapFS{"migrations/0001_init.sql": file("CREATE TABLE clientes (id int)")}
	if _, err := Run(ctx, conn, files); err != nil {
		t.Fatal(err)
	}

	files["migrations/0002_broken.sql"] = file("CREATE TABLE boletos (id int); SELECT coluna_inexistente")
	if _, err := Run(ctx, conn, files); err == nil {
		t.Fatal("migração quebrada deveria falhar")
	}
	var left bool
	if err := conn.QueryRow(ctx, "SELECT to_regclass('boletos') IS NOT NULL").Scan(&left); err != nil || left {
		t.Fatalf("migração quebrada deixou resto: %v, %v", left, err)
	}
	delete(files, "migrations/0002_broken.sql")

	files["migrations/0001_init.sql"] = file("CREATE TABLE clientes (id bigint)")
	if _, err := Run(ctx, conn, files); err == nil || !strings.Contains(err.Error(), "mudou depois de aplicada") {
		t.Fatalf("edição não detectada: %v", err)
	}
	other := fstest.MapFS{"migrations/0009_other.sql": file("SELECT 1")}
	if _, err := Run(ctx, conn, other); err == nil || !strings.Contains(err.Error(), "não conhece") {
		t.Fatalf("banco mais novo não detectado: %v", err)
	}
}

func TestDatabaseInvariants(t *testing.T) {
	passed := map[string]bool{}
	record := func(label string) {
		passed[strings.Fields(label)[0]] = true
	}
	conn, ctx := freshDB(t, record), t.Context()
	if _, err := Run(ctx, conn, db.Migrations); err != nil {
		t.Fatal(err)
	}
	script, err := os.ReadFile("../../db/invariants_test.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range splitSQL(string(script)) {
		results, err := conn.PgConn().Exec(ctx, stmt).ReadAll()
		if err != nil {
			t.Fatalf("%v\n%s", err, stmt)
		}
		for _, res := range results {
			for _, row := range res.Rows {
				if len(row) != 2 {
					t.Fatalf("verificação sem rótulo e resultado:\n%s", stmt)
				}
				if string(row[1]) != "t" {
					t.Errorf("falhou: %s", row[0])
					continue
				}
				record(string(row[0]))
			}
		}
	}
	if len(passed) != invariantChecks {
		t.Fatalf("passaram %d de %d verificações: %v", len(passed), invariantChecks, passed)
	}
}

// splitSQL separa por ponto e vírgula, fora de blocos $$. Cada comando roda na própria
// transação, porque os testes dependem de o relógio avançar entre eles.
func splitSQL(script string) []string {
	var out []string
	var current strings.Builder
	inBlock := false
	for line := range strings.Lines(script) {
		if strings.HasPrefix(line, "--") {
			continue
		}
		if strings.Count(line, "$$")%2 == 1 {
			inBlock = !inBlock
		}
		current.WriteString(line)
		if !inBlock && strings.HasSuffix(strings.TrimSpace(line), ";") {
			out = append(out, current.String())
			current.Reset()
		}
	}
	return out
}
