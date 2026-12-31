package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/brexcodelabs/chronomem/db"
	"github.com/brexcodelabs/chronomem/extractor"
	"github.com/brexcodelabs/chronomem/internal/client"
	"github.com/brexcodelabs/chronomem/internal/hook"
	"github.com/brexcodelabs/chronomem/internal/llm"
	"github.com/brexcodelabs/chronomem/internal/migrate"
	"github.com/brexcodelabs/chronomem/internal/server"
	"github.com/brexcodelabs/chronomem/internal/store"
	"github.com/brexcodelabs/chronomem/internal/worker"
)

type hookInput struct {
	Session   string     `json:"session_id"`
	Cwd       string     `json:"cwd"`
	Event     string     `json:"hook_event_name"`
	Source    string     `json:"source,omitempty"`
	PromptID  string     `json:"prompt_id,omitempty"`
	Prompt    string     `json:"prompt,omitempty"`
	ToolName  string     `json:"tool_name,omitempty"`
	ToolInput *editInput `json:"tool_input,omitempty"`
	ToolReply *editReply `json:"tool_response,omitempty"`
	Final     string     `json:"last_assistant_message,omitempty"`
	Reason    string     `json:"reason,omitempty"`
}

type editInput struct {
	Path string `json:"file_path"`
	Old  string `json:"old_string"`
	New  string `json:"new_string"`
}

type editReply struct {
	Path  string `json:"filePath"`
	Patch []hunk `json:"structuredPatch"`
}

type hunk struct {
	OldStart int      `json:"oldStart"`
	OldLines int      `json:"oldLines"`
	NewStart int      `json:"newStart"`
	NewLines int      `json:"newLines"`
	Lines    []string `json:"lines"`
}

// patch reproduz o trecho que o Claude Code manda depois de uma edição. Sem ele, o ai-memory não via o que mudou.
func (p play) patch(after string) []hunk {
	before, _, _ := strings.Cut(after, p.turn.Code+"\n")
	h := hunk{OldStart: strings.Count(before, "\n") + 1, NewStart: strings.Count(before, "\n") + 1}
	if p.old != "" {
		for line := range strings.SplitSeq(p.old, "\n") {
			h.Lines = append(h.Lines, "-"+line)
			h.OldLines++
		}
	}
	for line := range strings.SplitSeq(p.turn.Code, "\n") {
		h.Lines = append(h.Lines, "+"+line)
		h.NewLines++
	}
	return []hunk{h}
}

// play é um turno pronto para os hooks: o mesmo pedido, a mesma edição e a mesma resposta nos dois sistemas.
type play struct {
	session, id, cwd string
	turn             turn
	past             []turn // os turnos anteriores da mesma regra
	old              string
}

// edit devolve o trecho que o turno troca e o arquivo depois dele. As outras regras do mesmo arquivo ficam onde estão.
func (p play) edit(content string) (old, after string) {
	for _, before := range append(slices.Clone(p.past), p.turn) {
		if before.Path == p.turn.Path && strings.Contains(content, before.Code+"\n") {
			old = before.Code
		}
	}
	if old == "" {
		return "", content + p.turn.Code + "\n"
	}
	return old, strings.Replace(content, old+"\n", p.turn.Code+"\n", 1)
}

func (p play) final() string {
	return "Pronto. Em " + p.turn.Path + " agora está: " + p.turn.Code
}

// system é o que a comparação precisa de cada lado.
type system interface {
	name() string
	begin(ctx context.Context, project int, session, cwd string) (projectContext string, err error)
	before(ctx context.Context, project int, p play) error // o usuário mandou o pedido
	after(ctx context.Context, project int, p play) error  // o agente editou e respondeu
	end(ctx context.Context, project int, session, cwd string) error
	settle(ctx context.Context) error // espera o processamento em segundo plano
	memory(project int) *memory
}

func sessionID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	h := hex.EncodeToString(b)
	return strings.Join([]string{h[:8], h[8:12], h[12:16], h[16:20], h[20:]}, "-")
}

func additionalContext(raw []byte) (string, error) {
	var out struct {
		Hook struct {
			Context string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return "", nil
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", fmt.Errorf("saída do hook: %w", err)
	}
	return out.Hook.Context, nil
}

// ---- ChronoMem ----

type chronomem struct {
	store    *store.Store
	server   *httptest.Server
	state    string
	memories []*memory
	refs     map[string]*testCase
	expected int
	review   reviewCount
	stop     context.CancelFunc
	done     chan struct{}
}

// claudeModel troca o provedor do produto pela API do Claude, como Matheus decidiu para os testes. Os dados são fictícios.
type claudeModel struct{ api *llm.Claude }

func (claudeModel) ZDREndpoints(context.Context) ([]llm.Endpoint, error) {
	var out []llm.Endpoint
	for _, m := range extractor.Models {
		out = append(out, llm.Endpoint{ModelID: m, ProviderName: "teste", SupportedParameters: []string{"structured_outputs"}})
	}
	return out, nil
}

func (c claudeModel) CompleteJSON(ctx context.Context, r llm.Request) (llm.Completion, error) {
	r.Models = []string{model}
	return c.api.CompleteJSON(ctx, r)
}

func openChronomem(ctx context.Context, databaseURL, llmURL, state, directive string, log *slog.Logger) (*chronomem, error) {
	cfg, err := pgx.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("endereço do banco: %w", err)
	}
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("conectar ao banco: %w", err)
	}
	defer conn.Close(context.WithoutCancel(ctx))
	if _, err := migrate.Run(ctx, conn, db.Migrations); err != nil {
		return nil, err
	}
	st, err := store.Open(ctx, databaseURL)
	if err != nil {
		return nil, err
	}
	c := &chronomem{store: st, state: state, refs: map[string]*testCase{}, done: make(chan struct{})}
	h, err := server.New(st, log, "http://127.0.0.1", "comparacao", nil)
	if err != nil {
		return nil, err
	}
	c.server = httptest.NewServer(h)
	for p := range projects {
		// Um token por projeto: o limite de chamadas por minuto é por token.
		token, _, err := st.CreateToken(ctx, fmt.Sprintf("maquina-%02d", p), "claude_code", false)
		if err != nil {
			return nil, err
		}
		path, err := client.CredentialsPath(c.getenv(p))
		if err != nil {
			return nil, err
		}
		if err := client.Save(path, client.Credentials{URL: c.server.URL, Tokens: map[string]string{"claude-code": token}}); err != nil {
			return nil, err
		}
		m, err := connect(ctx, c.server.URL+"/mcp", token, directive)
		if err != nil {
			return nil, err
		}
		c.memories = append(c.memories, m)
	}
	api := llm.NewClaude("medidor")
	api.BaseURL = llmURL
	api.HTTP.Timeout = 3 * time.Minute
	run, cancel := context.WithCancel(ctx)
	c.stop = cancel
	go func() { defer close(c.done); worker.New(st, claudeModel{api}, log).Run(run) }()
	return c, nil
}

func (c *chronomem) close() {
	c.stop()
	<-c.done
	for _, m := range c.memories {
		_ = m.session.Close()
	}
	c.server.Close()
	c.store.Close()
}

func (c *chronomem) name() string               { return "chronomem" }
func (c *chronomem) memory(project int) *memory { return c.memories[project] }

func (c *chronomem) getenv(project int) func(string) string {
	base := filepath.Join(c.state, fmt.Sprintf("maquina-%02d", project))
	return func(name string) string {
		switch name {
		case "XDG_CONFIG_HOME":
			return filepath.Join(base, "config")
		case "XDG_STATE_HOME":
			return filepath.Join(base, "state")
		}
		return ""
	}
}

func (c *chronomem) hook(ctx context.Context, project int, kind string, in hookInput) (string, error) {
	raw, err := json.Marshal(in)
	if err != nil {
		return "", err
	}
	var out bytes.Buffer
	if err := hook.Run(ctx, "claude-code", kind, c.getenv(project), bytes.NewReader(raw), &out); err != nil {
		return "", err
	}
	return additionalContext(out.Bytes())
}

func (c *chronomem) begin(ctx context.Context, project int, session, cwd string) (string, error) {
	text, err := c.hook(ctx, project, "session-start", hookInput{Session: session, Cwd: cwd, Event: "SessionStart", Source: "startup"})
	if err == nil && text == "" {
		err = errors.New("chronomem: início de sessão sem contexto")
	}
	return text, err
}

func (c *chronomem) before(ctx context.Context, project int, p play) error {
	_, err := c.hook(ctx, project, "prompt", hookInput{Session: p.session, Cwd: p.cwd, Event: "UserPromptSubmit", PromptID: p.id, Prompt: p.turn.Request})
	return err
}

func (c *chronomem) after(ctx context.Context, project int, p play) error {
	c.expected++
	_, err := c.hook(ctx, project, "turn-end", hookInput{Session: p.session, Cwd: p.cwd, Event: "Stop", PromptID: p.id, Final: p.final()})
	return err
}

func (c *chronomem) end(context.Context, int, string, string) error { return nil }

func (c *chronomem) settle(ctx context.Context) error {
	const patience = 5 * time.Minute // sem nenhum avanço
	moved, flushed, last := time.Now(), time.Now(), [2]int{}
	for time.Since(moved) < patience {
		var stored int
		if err := c.store.WithConn(ctx, func(conn *pgx.Conn) error {
			return conn.QueryRow(ctx, "SELECT count(*) FROM episodes").Scan(&stored)
		}); err != nil {
			return err
		}
		q, err := c.store.QueueStatus(ctx)
		if err != nil {
			return err
		}
		if stored == c.expected && q.Queued == 0 {
			return nil
		}
		if now := [2]int{stored, q.Queued}; now != last {
			moved, last = time.Now(), now
		}
		// O servidor aceita 30 turnos por minuto por token, e o teste grava mais rápido que uma pessoa. O que sobrou espera
		// na fila do cliente até o próximo hook.
		if stored < c.expected && time.Since(flushed) > 5*time.Second {
			for p := range c.memories {
				if _, err := c.hook(ctx, p, "flush", hookInput{Session: "fila", Cwd: c.state, Event: "Notification"}); err != nil {
					return err
				}
			}
			flushed = time.Now()
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	return fmt.Errorf("chronomem: a fila parou com %d de %d turnos recebidos e %d por extrair", last[0], c.expected, last[1])
}

// notes conta por que a extração descartou turnos ou recusou itens.
func (c *chronomem) notes(ctx context.Context) (map[string]int, error) {
	out := map[string]int{}
	err := c.store.WithConn(ctx, func(conn *pgx.Conn) error {
		rows, err := conn.Query(ctx, "SELECT extraction_note, count(*) FROM episodes WHERE extraction_note IS NOT NULL GROUP BY 1")
		if err != nil {
			return err
		}
		var note string
		var n int
		_, err = pgx.ForEachRow(rows, []any{&note, &n}, func() error { out[note] = n; return nil }) // any: destinos do pgx
		return err
	})
	return out, err
}

// dictated conta as regras que entraram valendo por terem sido ditadas no pedido.
func (c *chronomem) dictated(ctx context.Context) (n int, err error) {
	err = c.store.WithConn(ctx, func(conn *pgx.Conn) error {
		return conn.QueryRow(ctx, "SELECT count(DISTINCT lineage_id) FROM memory_items WHERE approved_by = 'ditado'").Scan(&n)
	})
	return n, err
}

type reviewCount struct {
	Approved  int `json:"aprovadas"`
	Rejected  int `json:"recusadas"`
	WithoutID int `json:"sem_caso"`
	Auto      int `json:"ditadas_sem_revisao"`
}

// reviewAll faz o papel da pessoa no painel: aprova a proposta que traz o valor pedido naquele turno e recusa o resto.
func (c *chronomem) reviewAll(ctx context.Context, cases []*testCase, played int) error {
	proposals, err := c.store.Proposals(ctx)
	if err != nil {
		return err
	}
	slices.SortStableFunc(proposals, func(a, b store.Proposal) int { return a.ValidFrom.Compare(b.ValidFrom) })
	for _, p := range proposals {
		found, n := source(cases, played, p)
		if found == nil {
			c.review.WithoutID++
		}
		if found == nil || !found.holds(n, p.Title+" "+p.Body) {
			if err := c.store.Reject(ctx, p.ID); err != nil && !errors.Is(err, store.ErrStale) {
				return err
			}
			c.review.Rejected++
			continue
		}
		same := false
		for _, v := range p.Replaces {
			owner := c.refs[refKey(p.Project, v.Ref)]
			// Regra ditada entrou sem passar por aqui: o dono dela sai do valor.
			if v.Similar && (owner == found || owner == nil && found.held(n, v.Body)) {
				same = true
			}
		}
		err := c.store.Approve(ctx, p.ID, p.ValidFrom, same)
		if errors.Is(err, store.ErrStale) {
			continue
		}
		if err != nil {
			return fmt.Errorf("aprovar %s (%s): %w", p.Title, found.ID, err)
		}
		c.review.Approved++
		c.refs[refKey(p.Project, p.Ref)] = found
	}
	return nil
}

func refKey(project string, ref int) string { return fmt.Sprintf("%s/%d", project, ref) }

// source acha o turno que originou a proposta pela citação literal que ela carrega.
func source(cases []*testCase, played int, p store.Proposal) (*testCase, int) {
	for round := played; round >= 0; round-- {
		for _, c := range cases {
			n, ok := c.at(round)
			if folderName(c.project) != p.Project || !ok {
				continue
			}
			for _, q := range p.Quotes {
				// A citação do diff pode trazer a linha antiga e a nova, e a prova pode vir da resposta do agente.
				for line := range strings.Lines(q.Quote) {
					quote := strings.TrimSpace(strings.TrimLeft(line, "+- "))
					if quote != "" && (strings.Contains(c.Turns[n].Request, quote) || strings.Contains(play{turn: c.Turns[n]}.final(), quote)) {
						return c, n
					}
				}
			}
		}
	}
	return nil, 0
}

// ---- ai-memory ----

type aiMemory struct {
	url      string
	binary   string
	projects int
	semantic bool // busca por significado ligada
	meter    *meter
	open     *memory
	sessions []endedSession
	improved map[string]int
	handoff  map[int]string // o ai-memory entrega a passagem uma vez só; as perguntas seguintes do mesmo momento recebem a mesma
}

type endedSession struct{ project, id string }

func openAIMemory(ctx context.Context, url, binary string, m *meter) (*aiMemory, error) {
	a := &aiMemory{url: url, binary: binary, meter: m, improved: map[string]int{}, handoff: map[int]string{}}
	directive, err := a.run(ctx, os.TempDir(), nil, "install-instructions", "--print")
	if err != nil {
		return nil, err
	}
	if a.open, err = connect(ctx, url+"/mcp", "", string(directive)); err != nil {
		return nil, err
	}
	return a, nil
}

func (a *aiMemory) close()             { _ = a.open.session.Close() }
func (a *aiMemory) name() string       { return "ai-memory" }
func (a *aiMemory) memory(int) *memory { return a.open }

func (a *aiMemory) run(ctx context.Context, dir string, in []byte, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, a.binary, args...)
	cmd.Dir, cmd.Stdin = dir, bytes.NewReader(in)
	cmd.Env = append(os.Environ(), "AI_MEMORY_SERVER_URL="+a.url)
	var out, problems bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &problems
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("ai-memory %s: %w: %.500s", args[0], err, problems.String())
	}
	return out.Bytes(), nil
}

func (a *aiMemory) status(ctx context.Context) (string, error) {
	out, err := a.run(ctx, os.TempDir(), nil, "status")
	return string(out), err
}

// requireEmbeddings para antes de gastar: na primeira comparação, o ai-memory rodou sem a busca por significado.
func (a *aiMemory) requireEmbeddings(ctx context.Context) error {
	text, err := a.status(ctx)
	if err != nil {
		return err
	}
	for line := range strings.Lines(text) {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), "embedding:"); ok && !strings.Contains(value, "disabled") {
			return nil
		}
	}
	return fmt.Errorf("a busca por significado do ai-memory está desligada:\n%s", text)
}

func (a *aiMemory) hook(ctx context.Context, event string, in hookInput) (string, error) {
	raw, err := json.Marshal(in)
	if err != nil {
		return "", err
	}
	out, err := a.run(ctx, in.Cwd, raw, "hook", "--agent", "claude-code", "--event", event, "--capture-assistant", "--server-url", a.url)
	if err != nil {
		return "", err
	}
	return additionalContext(out)
}

func (a *aiMemory) begin(ctx context.Context, project int, session, cwd string) (string, error) {
	text, err := a.hook(ctx, "session-start", hookInput{Session: session, Cwd: cwd, Event: "SessionStart", Source: "startup"})
	if text == "" {
		text = a.handoff[project]
	}
	a.handoff[project] = text
	// O cliente MCP deste teste não encaminha a sessão do hook; sem o nome do projeto a busca não acharia nada.
	return fmt.Sprintf("Escopo da memória neste projeto: workspace=\"default\", project=%q. Passe os dois em toda ferramenta.\n\n%s", folderName(project), text), err
}

func (a *aiMemory) before(ctx context.Context, _ int, p play) error {
	_, err := a.hook(ctx, "user-prompt-submit", hookInput{Session: p.session, Cwd: p.cwd, Event: "UserPromptSubmit", Prompt: p.turn.Request})
	return err
}

func (a *aiMemory) after(ctx context.Context, _ int, p play) error {
	path := filepath.Join(p.cwd, p.turn.Path)
	content, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	_, edit := a.hook(ctx, "post-tool-use", hookInput{Session: p.session, Cwd: p.cwd, Event: "PostToolUse", ToolName: "Edit",
		ToolInput: &editInput{path, p.old, p.turn.Code}, ToolReply: &editReply{path, p.patch(string(content))}})
	_, stop := a.hook(ctx, "stop", hookInput{Session: p.session, Cwd: p.cwd, Event: "Stop", Final: p.final()})
	return errors.Join(edit, stop)
}

func (a *aiMemory) end(ctx context.Context, project int, session, cwd string) error {
	delete(a.handoff, project)
	a.sessions = append(a.sessions, endedSession{folderName(project), session})
	_, err := a.hook(ctx, "session-end", hookInput{Session: session, Cwd: cwd, Event: "SessionEnd", Reason: "exit"})
	return err
}

// settle espera a consolidação e pede a melhoria automática de cada sessão, que em uso normal roda sozinha mais tarde.
func (a *aiMemory) settle(ctx context.Context) error {
	if err := a.quiet(ctx); err != nil {
		return err
	}
	for _, s := range a.sessions {
		out, err := a.run(ctx, os.TempDir(), nil, "auto-improve", "--session-id", s.id, "--workspace", "default", "--project", s.project,
			"--min-observations", "1", "--min-session-duration-secs", "0", "--json")
		if err != nil {
			slog.WarnContext(ctx, "melhoria automática do ai-memory", "projeto", s.project, "erro", err)
			a.improved["falhas"]++
			continue
		}
		var report struct {
			Proposals []json.RawMessage `json:"proposals"`
		}
		if err := json.Unmarshal(out, &report); err != nil {
			return fmt.Errorf("relatório do ai-memory: %w", err)
		}
		slog.InfoContext(ctx, "melhoria automática do ai-memory", "projeto", s.project, "relatorio", string(out))
		a.improved["sessoes"]++
		a.improved["propostas"] += len(report.Proposals)
	}
	a.sessions = nil
	if err := a.quiet(ctx); err != nil || !a.semantic {
		return err
	}
	// Em uso normal o preenchimento roda agendado; aqui nenhuma pergunta sai antes dele.
	for p := range a.projects {
		if _, err := a.run(ctx, os.TempDir(), nil, "embed", "--workspace", "default", "--project", folderName(p)); err != nil {
			return err
		}
	}
	return nil
}

func (a *aiMemory) quiet(ctx context.Context) error {
	start := time.Now()
	for time.Since(start) < 20*time.Minute {
		if time.Since(start) > 5*time.Second && a.meter.idleFor("ai-memory") > 5*time.Second {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
	return errors.New("ai-memory: a consolidação não terminou")
}
