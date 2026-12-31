package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"
)

const (
	ClaudeBaseURL    = "https://api.anthropic.com/v1"
	claudeAPIVersion = "2026-10-21"

	// ClaudeModel é o único modelo com preço na tabela abaixo.
	ClaudeModel = "claude-haiku-5-5"
	// Dólares por milhão de tokens. O preço maior vale para o pedido inteiro que passa de longPrompt.
	claudeInput, claudeOutputPrice         = 0.10, 0.50
	claudeLongInput, claudeLongOutputPrice = 0.50, 2.50
	longPrompt                             = 100_000
)

// Claude fala direto com a API do Claude. Aqui não há garantia de retenção zero: ela depende do contrato da conta.
type Claude struct {
	BaseURL string
	APIKey  string
	HTTP    *http.Client
	Backoff time.Duration
}

func NewClaude(apiKey string) *Claude {
	return &Claude{BaseURL: ClaudeBaseURL, APIKey: apiKey, HTTP: &http.Client{Timeout: 60 * time.Second}, Backoff: time.Second}
}

type claudeFormat struct {
	Type   string          `json:"type"`
	Schema json.RawMessage `json:"schema"`
}

type claudeOutput struct {
	Effort string       `json:"effort"`
	Format claudeFormat `json:"format"`
}

type claudeRequest struct {
	Model        string       `json:"model"`
	MaxTokens    int          `json:"max_tokens"`
	System       string       `json:"system"`
	Messages     []message    `json:"messages"`
	OutputConfig claudeOutput `json:"output_config"`
}

type claudeResponse struct {
	Model      string `json:"model"`
	StopReason string `json:"stop_reason"`
	Content    []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
	Usage struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
	} `json:"usage"`
}

// CompleteJSON usa só o primeiro modelo: a API do Claude não recebe lista de reservas.
func (c *Claude) CompleteJSON(ctx context.Context, r Request) (Completion, error) {
	if len(r.Models) == 0 || len(r.Schema) == 0 || r.MaxTokens <= 0 {
		return Completion{}, errors.New("requisição sem modelo, schema ou limite de tokens")
	}
	if r.Models[0] != ClaudeModel {
		return Completion{}, fmt.Errorf("modelo sem preço cadastrado: %s", r.Models[0]) // sem custo, o teto diário não protege
	}
	body := claudeRequest{Model: r.Models[0], MaxTokens: r.MaxTokens, System: r.System,
		Messages:     []message{{Role: "user", Content: r.User}},
		OutputConfig: claudeOutput{Effort: "low", Format: claudeFormat{Type: "json_schema", Schema: r.Schema}}}
	t := transport{service: "API do Claude", baseURL: c.BaseURL, http: c.HTTP, backoff: c.Backoff,
		headers: map[string]string{"x-api-key": c.APIKey, "anthropic-version": claudeAPIVersion}}
	var out claudeResponse
	if err := t.do(ctx, http.MethodPost, "/messages", body, &out); err != nil {
		return Completion{}, err
	}
	done := Completion{Model: out.Model, Provider: "API do Claude", InputTokens: out.Usage.InputTokens,
		OutputTokens: out.Usage.OutputTokens, CostUSD: claudeCost(out.Usage.InputTokens, out.Usage.OutputTokens)}
	if out.StopReason != "end_turn" {
		return done, fmt.Errorf("%w: stop_reason %q", ErrUnusable, out.StopReason)
	}
	// A resposta pode começar com blocos de raciocínio; o JSON está no último bloco de texto.
	for i := len(out.Content) - 1; i >= 0; i-- {
		if out.Content[i].Type == "text" {
			done.Content = out.Content[i].Text
			return done, nil
		}
	}
	return done, fmt.Errorf("%w: sem bloco de texto", ErrUnusable)
}

func claudeCost(input, output int) float64 {
	in, out := claudeInput, claudeOutputPrice
	if input > longPrompt {
		in, out = claudeLongInput, claudeLongOutputPrice
	}
	return (float64(input)*in + float64(output)*out) / 1e6
}
