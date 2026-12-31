// Package client roda na máquina do usuário. Nunca acessa o banco e trata toda resposta do servidor só como dado.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/brexcodelabs/chronomem/internal/anchor"
)

const (
	requestTimeout = 10 * time.Second
	maxResponse    = 1 << 20
)

// Agents mapeia o nome usado na linha de comando para o nome usado no servidor.
var Agents = map[string]string{"claude-code": "claude_code", "codex": "codex", "antigravity": "antigravity"}

type Credentials struct {
	URL    string            `json:"url"`
	Tokens map[string]string `json:"tokens"` // agente da linha de comando -> token
}

// CredentialsPath segue ~/.config nos três sistemas, para as instruções de instalação serem iguais.
func CredentialsPath(getenv func(string) string) (string, error) {
	base := getenv("XDG_CONFIG_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("localizar pasta pessoal: %w", err)
		}
		base = filepath.Join(home, ".config")
	}
	return filepath.Join(base, "chronomem", "credentials"), nil
}

func Load(path string) (Credentials, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Credentials{}, errors.New("esta máquina ainda não tem token; rode `chronomem login`")
	}
	if err != nil {
		return Credentials{}, fmt.Errorf("ler credenciais: %w", err)
	}
	var c Credentials
	if err := json.Unmarshal(raw, &c); err != nil {
		return Credentials{}, fmt.Errorf("credenciais corrompidas em %s: %w", path, err)
	}
	return c, nil
}

// Save grava por arquivo temporário e troca, para uma queda no meio não corromper o arquivo.
func Save(path string, c Credentials) (err error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("criar pasta de credenciais: %w", err)
	}
	body, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".credentials-*") // CreateTemp usa modo 0600
	if err != nil {
		return fmt.Errorf("gravar credenciais: %w", err)
	}
	defer func() {
		if err != nil {
			_ = os.Remove(tmp.Name())
		}
	}()
	if _, err := tmp.Write(append(body, '\n')); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("gravar credenciais: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("gravar credenciais: %w", err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("gravar credenciais: %w", err)
	}
	return nil
}

// Token devolve o token do agente ou, com agent vazio, o primeiro em ordem alfabética.
func (c Credentials) Token(agent string) (string, error) {
	if agent == "" {
		names := make([]string, 0, len(c.Tokens))
		for name := range c.Tokens {
			names = append(names, name)
		}
		if len(names) == 0 {
			return "", errors.New("nenhum token gravado; rode `chronomem login`")
		}
		agent = slices.Min(names)
	}
	token := c.Tokens[agent]
	if token == "" {
		return "", fmt.Errorf("sem token para %s; rode `chronomem login --agent %s`", agent, agent)
	}
	return token, nil
}

// CleanURL aceita http só na própria máquina: fora dela o token viajaria em claro.
func CleanURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(raw), "/"))
	if err != nil || u.Host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" {
		return "", fmt.Errorf("endereço inválido %q; use algo como https://mem.exemplo.com", raw)
	}
	local := u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1"
	if u.Scheme != "https" && (u.Scheme != "http" || !local) {
		return "", errors.New("o endereço precisa ser https")
	}
	return u.String(), nil
}

type API struct {
	URL   string
	Token string
	HTTP  *http.Client
	// Reach, quando existe, é o prazo só da abertura da sessão: ela é pequena, e a demora dela diz se o servidor está no ar.
	Reach time.Duration
}

func NewAPI(baseURL, token string) *API {
	return &API{URL: baseURL, Token: token, HTTP: &http.Client{Timeout: requestTimeout,
		// Um redirecionamento poderia levar o token para outro endereço.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

type Me struct {
	Machine   string    `json:"machine"`
	Agent     string    `json:"agent"`
	ExpiresAt time.Time `json:"expires_at"`
}

func (a *API) Me(ctx context.Context) (Me, error) {
	var out Me
	return out, a.call(ctx, http.MethodGet, "/v1/me", nil, &out)
}

// StatusError é uma resposta de erro do servidor. As outras falhas de API são de rede.
type StatusError struct {
	Status  int
	Message string
}

func (e *StatusError) Error() string {
	if e.Status == http.StatusUnauthorized {
		return "token recusado: inválido, vencido ou revogado"
	}
	if e.Message == "" {
		return fmt.Sprintf("o servidor respondeu %d", e.Status)
	}
	return fmt.Sprintf("o servidor respondeu %d: %s", e.Status, e.Message)
}

type Place struct {
	Ctx       string          `json:"ctx"`
	ProjectID string          `json:"project_id"`
	Project   string          `json:"project"`
	ModuleID  string          `json:"module_id"`
	Module    string          `json:"module"`
	Epoch     int64           `json:"epoch"`
	Created   bool            `json:"created"`
	SimilarTo string          `json:"similar_to"`
	Index     *Index          `json:"index"`   // nil quando a cópia informada em Known ainda vale
	Anchors   []WatchedAnchor `json:"anchors"` // acompanham o índice
	// WaitingTurns vem em toda resposta, também quando o índice não mudou.
	WaitingTurns int `json:"waiting_turns"`
}

// WatchedAnchor é um trecho de código que esta máquina confere. Mine diz que ela já viu o trecho.
type WatchedAnchor struct {
	ID      string       `json:"id"`
	Path    string       `json:"path"`
	Snippet string       `json:"snippet"`
	State   anchor.State `json:"state"`
	Mine    bool         `json:"mine"`
}

type AnchorReport struct {
	ID      string       `json:"id"`
	State   anchor.State `json:"state"`
	Path    string       `json:"path"`
	Snippet string       `json:"snippet"`
}

func (a *API) ReportAnchors(ctx context.Context, ctxID string, reports []AnchorReport) error {
	return a.call(ctx, http.MethodPost, "/v1/anchors", struct {
		Ctx     string         `json:"ctx"`
		Anchors []AnchorReport `json:"anchors"`
	}{ctxID, reports}, nil)
}

type Index struct {
	Rules []struct {
		Ref           int    `json:"ref"`
		Text          string `json:"text"`
		PendingChange bool   `json:"pending_change"`
		NeedsReview   bool   `json:"needs_review"`
	} `json:"rules"`
	Items []struct {
		Ref           int    `json:"ref"`
		Title         string `json:"title"`
		Kind          string `json:"kind"`
		Trust         string `json:"trust"`
		PendingChange bool   `json:"pending_change"`
		NeedsReview   bool   `json:"needs_review"`
		TokenCost     int    `json:"token_cost"`
	} `json:"items"`
	Alerts []struct {
		Type  string `json:"type"`
		Topic string `json:"topic"`
		Ref   int    `json:"ref"`
	} `json:"alerts"`
	Omitted   int `json:"omitted"`
	Proposals []struct {
		Ref      int       `json:"ref"`
		Title    string    `json:"title"`
		Origin   string    `json:"origin"`
		Since    time.Time `json:"since"`
		Replaces *int      `json:"replaces"`
	} `json:"proposals"`
}

// Known identifica a cópia do índice que está em disco.
type Known struct {
	Epoch     int64  `json:"epoch"`
	ProjectID string `json:"project_id"`
	ModuleID  string `json:"module_id"`
	// Uma regra com data marcada começa ou termina sem mudar o epoch; pela data da cópia o servidor sabe se isso aconteceu.
	CopiedAt time.Time `json:"copied_at"`
}

func (a *API) StartSession(ctx context.Context, nativeID string, f Folder, known *Known) (Place, error) {
	if a.Reach > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, a.Reach)
		defer cancel()
	}
	var out Place
	return out, a.call(ctx, http.MethodPost, "/v1/sessions", struct {
		NativeSessionID string `json:"native_session_id"`
		Folder
		*Known
	}{nativeID, f, known}, &out)
}

type Episode struct {
	Ctx            string    `json:"ctx"`
	IdempotencyKey string    `json:"idempotency_key"`
	OccurredAt     time.Time `json:"occurred_at"`
	UserIntent     string    `json:"user_intent"`
	IntentPasted   bool      `json:"intent_pasted"`
	AssistantFinal string    `json:"assistant_final"`
	Diff           string    `json:"diff"`
	DiffStat       DiffStat  `json:"diff_stat"`
	Attribution    string    `json:"attribution"`
	NoiseReason    string    `json:"noise_reason"`
}

type DiffStat struct {
	Files     []FileStat `json:"files"`
	Omitted   int        `json:"omitted,omitempty"`   // arquivos além do limite da lista
	Truncated bool       `json:"truncated,omitempty"` // o diff não coube inteiro
	Orphan    bool       `json:"orphan,omitempty"`    // turno fechado sem o aviso de fim
	Unscanned string     `json:"unscanned,omitempty"` // por que a pasta não pôde ser comparada
}

type FileStat struct {
	Path    string `json:"path"`
	From    string `json:"from,omitempty"`
	Status  string `json:"status"`
	Added   int    `json:"added"`
	Removed int    `json:"removed"`
	Diff    bool   `json:"diff"` // o diff deste arquivo foi enviado
}

func (a *API) AddEpisode(ctx context.Context, e Episode) error {
	var out struct {
		State string `json:"state"`
	}
	return a.call(ctx, http.MethodPost, "/v1/episodes", e, &out)
}

type LinkRequest struct {
	Root      string `json:"root"`
	Project   string `json:"project"`
	Module    string `json:"module"`
	GitRemote string `json:"git_remote"`
	Create    bool   `json:"create"`
}

func (a *API) Link(ctx context.Context, req LinkRequest) (Place, error) {
	var out Place
	return out, a.call(ctx, http.MethodPost, "/v1/links", req, &out)
}

func (a *API) call(ctx context.Context, method, route string, in, out any) error { // any: corpo e destino JSON de cada rota
	var body io.Reader
	if in != nil {
		var raw bytes.Buffer
		enc := json.NewEncoder(&raw)
		enc.SetEscapeHTML(false) // código tem muito < e >; escapado, estouraria o limite do corpo
		if err := enc.Encode(in); err != nil {
			return err
		}
		body = &raw
	}
	req, err := http.NewRequestWithContext(ctx, method, a.URL+route, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+a.Token)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := a.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("falar com o servidor: %w", err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxResponse))
	if err != nil {
		return fmt.Errorf("ler resposta do servidor: %w", err)
	}
	if res.StatusCode == http.StatusNoContent {
		return nil
	}
	if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusAccepted {
		var problem struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(raw, &problem) // sem corpo JSON, o código já diz o suficiente
		return &StatusError{res.StatusCode, problem.Error}
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("resposta inesperada do servidor: %w", err)
	}
	return nil
}
