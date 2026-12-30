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
}

func NewAPI(baseURL, token string) *API {
	return &API{baseURL, token, &http.Client{Timeout: requestTimeout,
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

type Place struct {
	Ctx       string `json:"ctx"`
	ProjectID string `json:"project_id"`
	Project   string `json:"project"`
	ModuleID  string `json:"module_id"`
	Module    string `json:"module"`
	Created   bool   `json:"created"`
	SimilarTo string `json:"similar_to"`
}

func (a *API) StartSession(ctx context.Context, nativeID string, f Folder) (Place, error) {
	var out Place
	return out, a.call(ctx, http.MethodPost, "/v1/sessions", struct {
		NativeSessionID string `json:"native_session_id"`
		Folder
	}{nativeID, f}, &out)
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
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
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
	if res.StatusCode == http.StatusUnauthorized {
		return errors.New("token recusado: inválido, vencido ou revogado")
	}
	if res.StatusCode != http.StatusOK {
		var problem struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &problem) != nil || problem.Error == "" {
			return fmt.Errorf("o servidor respondeu %d", res.StatusCode)
		}
		return fmt.Errorf("o servidor respondeu %d: %s", res.StatusCode, problem.Error)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("resposta inesperada do servidor: %w", err)
	}
	return nil
}
