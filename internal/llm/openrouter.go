// Package llm fala com o OpenRouter. As opções de privacidade são fixas: quem chama não consegue afrouxá-las.
package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"strings"
	"time"
)

const (
	DefaultBaseURL  = "https://openrouter.ai/api/v1"
	maxResponseSize = 16 << 20
	maxAttempts     = 3
)

type Client struct {
	BaseURL string
	APIKey  string
	HTTP    *http.Client
	// Backoff é a primeira espera entre tentativas; dobra a cada uma.
	Backoff time.Duration
}

func New(apiKey string) *Client {
	return &Client{BaseURL: DefaultBaseURL, APIKey: apiKey, HTTP: &http.Client{Timeout: 60 * time.Second}, Backoff: time.Second}
}

type Endpoint struct {
	ModelID             string   `json:"model_id"`
	ProviderName        string   `json:"provider_name"`
	SupportedParameters []string `json:"supported_parameters"`
}

// ZDREndpoints lista os endpoints sem retenção de dados.
func (c *Client) ZDREndpoints(ctx context.Context) ([]Endpoint, error) {
	var out struct {
		Data []Endpoint `json:"data"`
	}
	if err := c.do(ctx, http.MethodGet, "/endpoints/zdr", nil, &out); err != nil {
		return nil, err
	}
	if len(out.Data) == 0 {
		return nil, errors.New("o OpenRouter devolveu uma lista ZDR vazia")
	}
	return out.Data, nil
}

type Request struct {
	Models     []string
	System     string
	User       string
	SchemaName string
	Schema     json.RawMessage
	MaxTokens  int
}

type Completion struct {
	Content      string
	Model        string
	Provider     string
	InputTokens  int
	OutputTokens int
	CostUSD      float64
}

type message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type maxPrice struct {
	Prompt     float64 `json:"prompt"`
	Completion float64 `json:"completion"`
}

type providerPrefs struct {
	DataCollection    string   `json:"data_collection"`
	ZDR               bool     `json:"zdr"`
	RequireParameters bool     `json:"require_parameters"`
	AllowFallbacks    bool     `json:"allow_fallbacks"`
	MaxPrice          maxPrice `json:"max_price"`
}

type jsonSchema struct {
	Name   string          `json:"name"`
	Strict bool            `json:"strict"`
	Schema json.RawMessage `json:"schema"`
}

type responseFormat struct {
	Type       string     `json:"type"`
	JSONSchema jsonSchema `json:"json_schema"`
}

type chatRequest struct {
	Models         []string       `json:"models"`
	Messages       []message      `json:"messages"`
	ResponseFormat responseFormat `json:"response_format"`
	MaxTokens      int            `json:"max_tokens"`
	Stream         bool           `json:"stream"`
	Provider       providerPrefs  `json:"provider"`
}

type chatResponse struct {
	Model    string `json:"model"`
	Provider string `json:"provider"`
	Choices  []struct {
		FinishReason string `json:"finish_reason"`
		Message      struct {
			Content string `json:"content"`
		} `json:"message"`
	} `json:"choices"`
	Usage struct {
		PromptTokens     int     `json:"prompt_tokens"`
		CompletionTokens int     `json:"completion_tokens"`
		Cost             float64 `json:"cost"`
	} `json:"usage"`
}

// CompleteJSON pede uma resposta presa ao schema.
func (c *Client) CompleteJSON(ctx context.Context, r Request) (Completion, error) {
	if len(r.Models) == 0 || len(r.Schema) == 0 || r.MaxTokens <= 0 {
		return Completion{}, errors.New("requisição sem modelo, schema ou limite de tokens")
	}
	body := chatRequest{
		Models:   r.Models,
		Messages: []message{{Role: "system", Content: r.System}, {Role: "user", Content: r.User}},
		ResponseFormat: responseFormat{Type: "json_schema",
			JSONSchema: jsonSchema{Name: r.SchemaName, Strict: true, Schema: r.Schema}},
		MaxTokens: r.MaxTokens,
		Provider: providerPrefs{DataCollection: "deny", ZDR: true, RequireParameters: true, AllowFallbacks: true,
			MaxPrice: maxPrice{Prompt: 0.3, Completion: 1.5}},
	}
	var out chatResponse
	if err := c.do(ctx, http.MethodPost, "/chat/completions", body, &out); err != nil {
		return Completion{}, err
	}
	if len(out.Choices) == 0 {
		return Completion{}, errors.New("resposta sem choices")
	}
	first := out.Choices[0]
	if first.FinishReason != "stop" {
		return Completion{}, fmt.Errorf("resposta interrompida: finish_reason %q", first.FinishReason)
	}
	return Completion{Content: first.Message.Content, Model: out.Model, Provider: out.Provider,
		InputTokens: out.Usage.PromptTokens, OutputTokens: out.Usage.CompletionTokens, CostUSD: out.Usage.Cost}, nil
}

// APIError guarda o status; o corpo da requisição nunca entra na mensagem.
type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("OpenRouter respondeu %d: %s", e.Status, e.Message)
}

func (e *APIError) retryable() bool {
	return e.Status == http.StatusRequestTimeout || e.Status == http.StatusTooManyRequests || e.Status >= 500
}

func (c *Client) do(ctx context.Context, method, path string, body, out any) error { // any: corpo e destino de encoding/json
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return fmt.Errorf("montar requisição: %w", err)
		}
	}
	wait := c.Backoff
	for attempt := 1; ; attempt++ {
		err := c.once(ctx, method, path, payload, out)
		var apiErr *APIError
		if err == nil || ctx.Err() != nil || attempt == maxAttempts || (errors.As(err, &apiErr) && !apiErr.retryable()) {
			return err
		}
		select {
		case <-ctx.Done():
			return errors.Join(ctx.Err(), err)
		case <-time.After(wait + rand.N(wait/2+1)):
		}
		wait *= 2
	}
}

func (c *Client) once(ctx context.Context, method, path string, payload []byte, out any) error { // any: destino de encoding/json
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.BaseURL, "/")+path, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("montar requisição: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.APIKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("chamar OpenRouter: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseSize))
	if err != nil {
		return fmt.Errorf("ler resposta: %w", err)
	}
	// O OpenRouter pode devolver 200 com um objeto error quando o provedor falha depois de aceitar.
	var failure struct {
		Error *struct {
			Code    json.RawMessage `json:"code"`
			Message string          `json:"message"`
		} `json:"error"`
	}
	parseErr := json.Unmarshal(raw, &failure)
	if resp.StatusCode != http.StatusOK || failure.Error != nil {
		apiErr := &APIError{Status: resp.StatusCode, Message: "sem detalhe"}
		if failure.Error != nil {
			apiErr.Message = failure.Error.Message
			var code int
			if resp.StatusCode == http.StatusOK && json.Unmarshal(failure.Error.Code, &code) == nil {
				apiErr.Status = code
			}
		}
		return apiErr
	}
	if parseErr != nil {
		return fmt.Errorf("resposta não é JSON: %w", parseErr)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("resposta em formato inesperado: %w", err)
	}
	return nil
}
