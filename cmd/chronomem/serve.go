package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"text/tabwriter"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/brexcodelabs/chronomem/db"
	"github.com/brexcodelabs/chronomem/internal/client"
	"github.com/brexcodelabs/chronomem/internal/config"
	"github.com/brexcodelabs/chronomem/internal/llm"
	"github.com/brexcodelabs/chronomem/internal/migrate"
	"github.com/brexcodelabs/chronomem/internal/review"
	"github.com/brexcodelabs/chronomem/internal/server"
	"github.com/brexcodelabs/chronomem/internal/store"
	"github.com/brexcodelabs/chronomem/internal/worker"
	"github.com/brexcodelabs/chronomem/web"
)

const (
	defaultListen = "127.0.0.1:8080"
	drainTimeout  = 15 * time.Second
)

// version é gravada no build com -ldflags "-X main.version=…".
var version = "dev"

func openStore(ctx context.Context, getenv func(string) string) (*store.Store, error) {
	dsn, err := config.DatabaseURL(getenv)
	if err != nil {
		return nil, err
	}
	return store.Open(ctx, dsn)
}

func runServe(ctx context.Context, args []string, getenv func(string) string, out io.Writer) error {
	if err := parse(newFlags("serve"), args, 0); err != nil {
		return err
	}
	publicURL := getenv("CHRONOMEM_PUBLIC_URL")
	if publicURL == "" {
		return fmt.Errorf("CHRONOMEM_PUBLIC_URL: %w", config.ErrNotSet)
	}
	st, err := openStore(ctx, getenv)
	if err != nil {
		return err
	}
	defer st.Close()
	if err := st.WithConn(ctx, func(conn *pgx.Conn) error {
		pending, err := migrate.Pending(ctx, conn, db.Migrations)
		if err == nil && len(pending) > 0 {
			err = fmt.Errorf("faltam migrações (%s); rode `chronomem migrate` antes", strings.Join(pending, ", "))
		}
		return err
	}); err != nil {
		return err
	}
	log := slog.New(slog.NewJSONHandler(out, nil))
	extraction, err := startExtraction(ctx, st, getenv, log)
	if err != nil {
		return err
	}
	defer extraction.wait()
	panel, err := openPanel(st, getenv, publicURL, extraction.paused, log)
	if err != nil {
		return err
	}
	handler, err := server.New(st, log, publicURL, version, panel)
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp", listenAddress(getenv))
	if err != nil {
		return fmt.Errorf("abrir porta: %w", err)
	}
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second,
		WriteTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 16 << 10,
		ErrorLog: slog.NewLogLogger(log.Handler(), slog.LevelWarn)}
	log.InfoContext(ctx, "no ar", "endereco", listener.Addr().String(), "versao", version)

	failed := make(chan error, 1)
	go func() { failed <- srv.Serve(listener) }()
	select {
	case err := <-failed:
		return fmt.Errorf("servidor parou: %w", err)
	case <-ctx.Done():
	}
	drain, cancel := context.WithTimeout(context.WithoutCancel(ctx), drainTimeout)
	defer cancel()
	if err := srv.Shutdown(drain); err != nil {
		return fmt.Errorf("encerrar conexões: %w", err)
	}
	log.InfoContext(drain, "encerrado")
	return nil
}

type extraction struct {
	paused func() string
	wait   func()
}

// optionalSecret lê um segredo que o servidor dispensa. Arquivo que ainda não existe conta como não configurado;
// arquivo vazio ou ilegível continua sendo erro.
func optionalSecret(getenv func(string) string, name string) (string, error) {
	value, err := config.Secret(getenv, name)
	if errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("%s: o arquivo %s não existe: %w", name, getenv(name), config.ErrNotSet)
	}
	return value, err
}

// newWorker devolve nil sem erro quando nenhum provedor tem chave.
func newWorker(st *store.Store, getenv func(string) string, log *slog.Logger) (*worker.Worker, error) {
	openRouter, openRouterErr := optionalSecret(getenv, "CHRONOMEM_OPENROUTER_KEY_FILE")
	claude, claudeErr := optionalSecret(getenv, "CHRONOMEM_ANTHROPIC_KEY_FILE")
	for _, err := range []error{openRouterErr, claudeErr} {
		if err != nil && !errors.Is(err, config.ErrNotSet) {
			return nil, err
		}
	}
	switch {
	case openRouter != "" && claude != "":
		return nil, errors.New("defina só uma chave de extração: CHRONOMEM_OPENROUTER_KEY_FILE ou CHRONOMEM_ANTHROPIC_KEY_FILE")
	case openRouter != "":
		log.Info("extração ligada", "provedor", "OpenRouter")
		return worker.New(st, llm.New(openRouter), log), nil
	case claude != "":
		log.Info("extração ligada", "provedor", "API do Claude", "modelo", llm.ClaudeModel)
		return worker.NewClaude(st, llm.NewClaude(claude), log), nil
	}
	log.Warn("extração desligada", "openrouter", openRouterErr.Error(), "claude", claudeErr.Error())
	return nil, nil
}

// startExtraction liga o worker. Sem chave de provedor, o servidor segue capturando e a fila espera.
func startExtraction(ctx context.Context, st *store.Store, getenv func(string) string, log *slog.Logger) (extraction, error) {
	w, err := newWorker(st, getenv, log)
	if err != nil {
		return extraction{}, err
	}
	if w == nil {
		return extraction{func() string { return "falta a chave do provedor de modelos" }, func() {}}, nil
	}
	ctx, cancel := context.WithCancel(ctx)
	var running sync.WaitGroup
	running.Go(func() { w.Run(ctx) })
	return extraction{w.Paused, func() { cancel(); running.Wait() }}, nil
}

// openPanel devolve nil sem erro quando o painel não foi configurado.
func openPanel(st *store.Store, getenv func(string) string, publicURL string, paused func() string, log *slog.Logger) (http.Handler, error) {
	raw, err := optionalSecret(getenv, "CHRONOMEM_REVIEW_KEY_FILE")
	if errors.Is(err, config.ErrNotSet) {
		log.Warn("painel de revisão desligado", "motivo", err.Error())
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	key, err := review.ParseKey(raw)
	if err != nil {
		return nil, err
	}
	public, err := url.Parse(publicURL)
	if err != nil {
		return nil, fmt.Errorf("CHRONOMEM_PUBLIC_URL: %w", err)
	}
	site, err := fs.Sub(web.Dist, "dist")
	if err != nil {
		return nil, fmt.Errorf("abrir interface do painel: %w", err)
	}
	return review.New(st, key, public.Scheme+"://"+public.Host, site, paused, log)
}

// runReviewKey escreve o segredo na saída, para ir direto a um arquivo, e as instruções na saída de erro.
func runReviewKey(args []string, in io.Reader, out, instructions io.Writer) error {
	flags := newFlags("review-key")
	account := flags.String("account", "revisor", "nome que aparece no aplicativo de códigos")
	if err := parse(flags, args, 0); err != nil {
		return err
	}
	fmt.Fprintf(instructions, "Digite uma senha de %d caracteres ou mais e tecle Enter:\n", review.MinPassword)
	line, err := bufio.NewReader(io.LimitReader(in, 1024)).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("ler senha: %w", err)
	}
	key, uri, err := review.NewKey(strings.TrimRight(line, "\r\n"), *account)
	if err != nil {
		return err
	}
	if err := json.NewEncoder(out).Encode(key); err != nil {
		return fmt.Errorf("gravar chave: %w", err)
	}
	fmt.Fprintf(instructions, "Cadastre no aplicativo de códigos do celular. Este endereço não aparece de novo:\n%s\n", uri)
	return nil
}

func listenAddress(getenv func(string) string) string {
	if address := getenv("CHRONOMEM_LISTEN"); address != "" {
		return address
	}
	return defaultListen
}

// runHealthcheck existe porque a imagem não tem shell nem curl.
func runHealthcheck(ctx context.Context, getenv func(string) string) error {
	_, port, err := net.SplitHostPort(listenAddress(getenv))
	if err != nil {
		return fmt.Errorf("CHRONOMEM_LISTEN: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:"+port+"/healthz", nil)
	if err != nil {
		return err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusNoContent {
		return fmt.Errorf("o servidor respondeu %d", res.StatusCode)
	}
	return nil
}

func runToken(ctx context.Context, args []string, getenv func(string) string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("uso: chronomem token create|list|revoke")
	}
	flags := newFlags("token " + args[0])
	switch args[0] {
	case "create":
		machine := flags.String("machine", "", "nome da máquina, como notebook")
		agent := flags.String("agent", "", "claude-code, codex ou antigravity")
		rotate := flags.Bool("rotate", false, "revoga o token atual desta máquina e agente")
		if err := parse(flags, args[1:], 0); err != nil {
			return err
		}
		serverAgent, ok := client.Agents[*agent]
		if !ok {
			return errAgent
		}
		if name := strings.TrimSpace(*machine); name == "" || len(name) > 60 {
			return errors.New("informe --machine com até 60 bytes")
		}
		st, err := openStore(ctx, getenv)
		if err != nil {
			return err
		}
		defer st.Close()
		token, expires, err := st.CreateToken(ctx, strings.TrimSpace(*machine), serverAgent, *rotate)
		if errors.Is(err, store.ErrActiveToken) {
			return fmt.Errorf("%w; use --rotate para trocar", err)
		}
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "%s\n\nEste token aparece só agora. Vence em %s.\nNa máquina %q, rode: chronomem login --agent %s\n",
			token, expires.Format("02/01/2006"), *machine, *agent)
		return nil
	case "list":
		if err := parse(flags, args[1:], 0); err != nil {
			return err
		}
		st, err := openStore(ctx, getenv)
		if err != nil {
			return err
		}
		defer st.Close()
		rows, err := st.ListTokens(ctx)
		if err != nil {
			return err
		}
		table := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
		fmt.Fprintln(table, "ID\tMÁQUINA\tAGENTE\tESTADO\tVENCE\tÚLTIMO USO")
		for _, r := range rows {
			used := "nunca"
			if r.LastUsed != nil {
				used = r.LastUsed.Format("02/01/2006 15:04")
			}
			fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\t%s\n", r.ID, r.Machine, r.Agent, r.State, r.ExpiresAt.Format("02/01/2006"), used)
		}
		return table.Flush()
	case "revoke":
		if err := parse(flags, args[1:], 1); err != nil {
			return err
		}
		st, err := openStore(ctx, getenv)
		if err != nil {
			return err
		}
		defer st.Close()
		if err := st.RevokeToken(ctx, flags.Arg(0)); err != nil {
			return err
		}
		fmt.Fprintln(out, "token revogado")
		return nil
	default:
		return fmt.Errorf("comando desconhecido: token %s", args[0])
	}
}
