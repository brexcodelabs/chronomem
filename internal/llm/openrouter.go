package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"
)

const DefaultBaseURL = "https://openrouter.ai/api/v1"

// Client fala com o OpenRouter. As opções de privacidade são fixas: quem chama não consegue afrouxá-las.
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

func (c *Client) transport() transport {
	return transport{service: "OpenRouter", baseURL: c.BaseURL, http: c.HTTP, backoff: c.Backoff,
		headers: map[string]string{"Authorization": "Bearer " + c.APIKey}}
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
	if err := c.transport().do(ctx, http.MethodGet, "/endpoints/zdr", nil, &out); err != nil {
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
	if err := c.transport().do(ctx, http.MethodPost, "/chat/completions", body, &out); err != nil {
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
