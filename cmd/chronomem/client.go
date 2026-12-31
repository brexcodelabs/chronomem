package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/brexcodelabs/chronomem/internal/client"
	"github.com/brexcodelabs/chronomem/internal/hook"
	"github.com/brexcodelabs/chronomem/internal/project"
)

func runLogin(ctx context.Context, args []string, getenv func(string) string, in io.Reader, out io.Writer) error {
	flags := newFlags("login")
	rawURL := flags.String("url", "", "endereço do servidor, como https://mem.exemplo.com")
	agent := flags.String("agent", "", "claude-code, codex ou antigravity")
	if err := parse(flags, args, 0); err != nil {
		return err
	}
	serverAgent, ok := client.Agents[*agent]
	if !ok {
		return errAgent
	}
	path, err := client.CredentialsPath(getenv)
	if err != nil {
		return err
	}
	creds := client.Credentials{}
	if _, statErr := os.Stat(path); statErr == nil {
		if creds, err = client.Load(path); err != nil {
			return err
		}
	}
	if *rawURL != "" {
		clean, err := client.CleanURL(*rawURL)
		if err != nil {
			return err
		}
		if creds.URL != "" && creds.URL != clean {
			creds.Tokens = nil // tokens de outro servidor não servem neste
		}
		creds.URL = clean
	}
	if creds.URL == "" {
		return errors.New("informe --url na primeira vez")
	}
	fmt.Fprintln(out, "Cole o token e tecle Enter:")
	line, err := bufio.NewReader(io.LimitReader(in, 4096)).ReadString('\n')
	token := strings.TrimSpace(line)
	if token == "" {
		return errors.Join(errors.New("nenhum token recebido"), ignoreEOF(err))
	}
	me, err := client.NewAPI(creds.URL, token).Me(ctx)
	if err != nil {
		return err
	}
	if me.Agent != serverAgent {
		return fmt.Errorf("este token é do agente %s, não de %s", me.Agent, *agent)
	}
	if creds.Tokens == nil {
		creds.Tokens = map[string]string{}
	}
	creds.Tokens[*agent] = token
	if err := client.Save(path, creds); err != nil {
		return err
	}
	fmt.Fprintf(out, "token de %s na máquina %q gravado em %s; vence em %s\n", *agent, me.Machine, path, me.ExpiresAt.Local().Format("02/01/2006"))
	return nil
}

func ignoreEOF(err error) error {
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

// runAuthHeaders imprime só o JSON que Claude Code e Codex leem a cada conexão.
func runAuthHeaders(args []string, getenv func(string) string, out io.Writer) error {
	flags := newFlags("auth-headers")
	agent := flags.String("agent", "", "claude-code, codex ou antigravity")
	if err := parse(flags, args, 0); err != nil {
		return err
	}
	if _, ok := client.Agents[*agent]; !ok {
		return errAgent
	}
	creds, err := loadCredentials(getenv)
	if err != nil {
		return err
	}
	token, err := creds.Token(*agent)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(map[string]string{"Authorization": "Bearer " + token})
}

func runLink(ctx context.Context, args []string, getenv func(string) string, out io.Writer) error {
	flags := newFlags("link")
	existing := flags.String("project", "", "liga a pasta a um projeto que já existe")
	fresh := flags.String("new", "", "cria um projeto com este nome e liga a pasta a ele")
	module := flags.String("module", "", "nome do módulo; o padrão é o nome da pasta")
	writeAnchor := flags.Bool("anchor", false, "grava "+project.AnchorFile+" para outras máquinas acharem o projeto")
	if err := parse(flags, args, 0); err != nil {
		return err
	}
	if *existing != "" && *fresh != "" {
		return errors.New("use --project ou --new, não os dois")
	}
	explicit := *existing + *fresh
	if explicit == "" && *module != "" {
		return errors.New("--module só vale junto com --project ou --new")
	}
	creds, err := loadCredentials(getenv)
	if err != nil {
		return err
	}
	token, err := creds.Token("")
	if err != nil {
		return err
	}
	folder, err := client.Inspect(ctx, ".")
	if err != nil {
		return err
	}
	api, root := client.NewAPI(creds.URL, token), folder.Root()
	var place client.Place
	if explicit == "" {
		place, err = api.StartSession(ctx, "link", folder, nil)
	} else {
		// Ligar de propósito vale para a pasta atual, mesmo dentro de um repositório maior.
		root = folder.Cwd
		if *module == "" {
			*module = filepath.Base(root)
		}
		place, err = api.Link(ctx, client.LinkRequest{Root: root, Project: explicit, Module: *module,
			GitRemote: folder.GitRemote, Create: *fresh != ""})
	}
	if err != nil {
		return err
	}
	verb := "ligada ao"
	if place.Created {
		verb = "ligada ao novo"
	}
	fmt.Fprintf(out, "%s %s projeto %s, módulo %s\n", root, verb, place.Project, place.Module)
	if place.SimilarTo != "" {
		fmt.Fprintf(out, "Já existe um projeto %q. Se for o mesmo, rode: chronomem link --project %s\n", place.SimilarTo, place.SimilarTo)
	}
	if err := hook.Prepare(ctx, getenv, root, explicit != ""); err != nil {
		return fmt.Errorf("a pasta foi ligada, mas a primeira leitura falhou: %w", err)
	}
	if *writeAnchor {
		file, err := client.WriteAnchor(root, project.Anchor{Project: place.ProjectID, Module: place.Module})
		if err != nil {
			return err
		}
		fmt.Fprintln(out, "âncora em", file)
	}
	return nil
}

func loadCredentials(getenv func(string) string) (client.Credentials, error) {
	path, err := client.CredentialsPath(getenv)
	if err != nil {
		return client.Credentials{}, err
	}
	return client.Load(path)
}

func runHook(ctx context.Context, args []string, getenv func(string) string, in io.Reader, out io.Writer) error {
	if len(args) != 2 {
		return errors.New("uso: chronomem hook claude-code|codex|antigravity session-start|subagent-start|prompt|turn-end|turn-cut|flush|session-end")
	}
	return hook.Run(ctx, args[0], args[1], getenv, in, out)
}

func runSpool(ctx context.Context, args []string, getenv func(string) string, out io.Writer) error {
	if len(args) != 1 || (args[0] != "status" && args[0] != "replay") {
		return errors.New("uso: chronomem spool status|replay")
	}
	if args[0] == "replay" {
		creds, err := loadCredentials(getenv)
		if err != nil {
			return err
		}
		requeued, sent, err := hook.Replay(ctx, getenv, creds)
		fmt.Fprintf(out, "%d de volta à fila, %d enviados agora; o resto sai nos próximos turnos\n", requeued, sent)
		return err
	}
	st, err := hook.Status(getenv)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "na fila: %d\nenviados nos últimos 7 dias: %d\nrecusados: %d\n", st.Pending, st.Sent, st.Failed)
	if st.LastError != "" {
		fmt.Fprintln(out, "último erro:", st.LastError)
	}
	return nil
}
