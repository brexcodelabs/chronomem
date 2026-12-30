// Command chronomem reúne servidor e cliente em um binário.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/brexcodelabs/chronomem/db"
	"github.com/brexcodelabs/chronomem/internal/config"
	"github.com/brexcodelabs/chronomem/internal/doctor"
	"github.com/brexcodelabs/chronomem/internal/llm"
	"github.com/brexcodelabs/chronomem/internal/migrate"
)

const usage = `uso: chronomem <comando>

  migrate   aplica as migrações pendentes
  doctor    confere banco, endpoints ZDR e extração`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Getenv, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "chronomem:", err)
		stop()
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, getenv func(string) string, out io.Writer) error {
	if len(args) != 1 {
		return errors.New(usage)
	}
	switch args[0] {
	case "migrate":
		return runMigrate(ctx, getenv, out)
	case "doctor":
		return runDoctor(ctx, getenv, out)
	default:
		return fmt.Errorf("comando desconhecido %q\n%s", args[0], usage)
	}
}

func runMigrate(ctx context.Context, getenv func(string) string, out io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	dsn, err := config.DatabaseURL(getenv)
	if err != nil {
		return err
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return fmt.Errorf("conectar ao banco: %w", err)
	}
	defer conn.Close(context.WithoutCancel(ctx))
	applied, err := migrate.Run(ctx, conn, db.Migrations)
	for _, name := range applied {
		fmt.Fprintln(out, "aplicada", name)
	}
	if err == nil && len(applied) == 0 {
		fmt.Fprintln(out, "nada a aplicar")
	}
	return err
}

func runDoctor(ctx context.Context, getenv func(string) string, out io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	var results []doctor.Result

	dsn, err := config.DatabaseURL(getenv)
	switch {
	case errors.Is(err, config.ErrNotSet):
		results = append(results, doctor.Result{Name: "banco", Status: doctor.Skipped, Detail: err.Error()})
	case err != nil:
		results = append(results, doctor.Result{Name: "banco", Status: doctor.Failed, Detail: err.Error()})
	default:
		results = append(results, doctor.Database(ctx, dsn, db.Migrations)...)
	}

	key, err := config.Secret(getenv, "CHRONOMEM_OPENROUTER_KEY_FILE")
	switch {
	case errors.Is(err, config.ErrNotSet):
		results = append(results, doctor.Result{Name: "modelos", Status: doctor.Skipped, Detail: err.Error()})
	case err != nil:
		results = append(results, doctor.Result{Name: "modelos", Status: doctor.Failed, Detail: err.Error()})
	default:
		results = append(results, doctor.Models(ctx, llm.New(key), doctor.ExtractionModels)...)
	}

	key, err = config.Secret(getenv, "CHRONOMEM_ANTHROPIC_KEY_FILE")
	switch {
	case errors.Is(err, config.ErrNotSet):
		results = append(results, doctor.Result{Name: "teste na API do Claude", Status: doctor.Skipped, Detail: err.Error()})
	case err != nil:
		results = append(results, doctor.Result{Name: "teste na API do Claude", Status: doctor.Failed, Detail: err.Error()})
	default:
		results = append(results, doctor.Claude(ctx, llm.NewClaude(key), doctor.ClaudeTestModel))
	}

	for _, r := range results {
		fmt.Fprintf(out, "[%s] %s: %s\n", r.Status, r.Name, r.Detail)
	}
	if !doctor.Healthy(results) {
		return errors.New("há verificações com falha")
	}
	return nil
}
