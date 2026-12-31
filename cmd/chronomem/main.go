// Command chronomem reúne servidor e cliente em um binário.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata" // a imagem não traz fusos horários, e o painel mostra datas locais

	"github.com/jackc/pgx/v5"

	"github.com/brexcodelabs/chronomem/db"
	"github.com/brexcodelabs/chronomem/extractor"
	"github.com/brexcodelabs/chronomem/internal/config"
	"github.com/brexcodelabs/chronomem/internal/doctor"
	"github.com/brexcodelabs/chronomem/internal/llm"
	"github.com/brexcodelabs/chronomem/internal/migrate"
)

const usage = `uso: chronomem <comando>

Servidor
  migrate        aplica as migrações e as permissões do papel do servidor
  serve          sobe o servidor MCP
  healthcheck    confere se o servidor local responde
  token          create, list ou revoke
  review-key     cria a senha e o código do painel de revisão
  purge          apaga o texto de um episódio e o que só ele sustentava
  doctor         confere banco, endpoints ZDR e extração

Máquina com os agentes
  login          grava o token de um agente
  link           liga a pasta atual a um projeto
  hook           atende os eventos dos agentes
  spool          status ou replay da fila de envio
  auth-headers   imprime o cabeçalho que o agente envia`

var errAgent = errors.New("informe --agent claude-code, codex ou antigravity")

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Getenv, os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "chronomem:", err)
		stop()
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, getenv func(string) string, in io.Reader, out io.Writer) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	name, rest := args[0], args[1:]
	switch name {
	case "serve":
		return runServe(ctx, rest, getenv, out)
	case "token":
		return runToken(ctx, rest, getenv, out)
	case "review-key":
		return runReviewKey(rest, in, out, os.Stderr)
	case "purge":
		return runPurge(ctx, rest, getenv, in, out)
	case "login":
		return runLogin(ctx, rest, getenv, in, out)
	case "link":
		return runLink(ctx, rest, getenv, out)
	case "hook":
		return runHook(ctx, rest, getenv, in, out)
	case "spool":
		return runSpool(ctx, rest, getenv, out)
	case "auth-headers":
		return runAuthHeaders(rest, getenv, out)
	}
	if len(rest) > 0 {
		return errors.New(usage)
	}
	switch name {
	case "migrate":
		return runMigrate(ctx, getenv, out)
	case "doctor":
		return runDoctor(ctx, getenv, out)
	case "healthcheck":
		return runHealthcheck(ctx, getenv)
	default:
		return fmt.Errorf("comando desconhecido %q\n%s", name, usage)
	}
}

func newFlags(name string) *flag.FlagSet {
	flags := flag.NewFlagSet("chronomem "+name, flag.ContinueOnError)
	flags.SetOutput(io.Discard) // o erro devolvido por parse já traz a causa
	return flags
}

func parse(flags *flag.FlagSet, args []string, positional int) error {
	err := flags.Parse(args)
	if err == nil && flags.NArg() != positional {
		err = fmt.Errorf("esperado(s) %d argumento(s), veio(vieram) %d", positional, flags.NArg())
	}
	if err != nil {
		var help strings.Builder
		flags.SetOutput(&help)
		flags.PrintDefaults()
		return fmt.Errorf("%s: %w\n%s", flags.Name(), err, help.String())
	}
	return nil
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
	if err != nil {
		return err
	}
	if len(applied) == 0 {
		fmt.Fprintln(out, "nada a aplicar")
	}
	password, err := config.Secret(getenv, "CHRONOMEM_APP_PASSWORD_FILE")
	if errors.Is(err, config.ErrNotSet) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := migrate.EnsureAppRole(ctx, conn, config.AppRole, password); err != nil {
		return err
	}
	fmt.Fprintln(out, "permissões do papel", config.AppRole, "aplicadas")
	return nil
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
		results = append(results, doctor.Models(ctx, llm.New(key), extractor.Models)...)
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
