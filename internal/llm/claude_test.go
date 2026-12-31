package llm

import (
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestClaudeRequestAndAnswer(t *testing.T) {
	stop, calls := "end_turn", 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body claudeRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if r.URL.Path != "/messages" || r.Header.Get("x-api-key") != "chave-de-teste" || r.Header.Get("anthropic-version") == "" {
			t.Errorf("caminho ou cabeçalho errado: %s", r.URL.Path)
		}
		if body.OutputConfig.Format.Type != "json_schema" || len(body.OutputConfig.Format.Schema) == 0 {
			t.Error("schema ausente")
		}
		if stop == "limite" {
			calls++
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"type":"error","error":{"type":"rate_limit_error","message":"x","details":{"error_code":"enforced_spend_limit_reached"}}}`)
			return
		}
		_, _ = io.WriteString(w, `{"stop_reason":"`+stop+`","content":[{"type":"thinking","thinking":""},
			{"type":"text","text":"{}"}],"usage":{"input_tokens":1000,"output_tokens":100}}`)
	}))
	t.Cleanup(srv.Close)
	request := request
	request.Models = []string{ClaudeModel}
	c := &Claude{BaseURL: srv.URL, APIKey: "chave-de-teste", HTTP: srv.Client(), Backoff: time.Millisecond}

	got, err := c.CompleteJSON(t.Context(), request)
	if err != nil || got.Content != "{}" || got.InputTokens != 1000 || math.Abs(got.CostUSD-0.00015) > 1e-12 {
		t.Fatalf("%+v, %v", got, err)
	}
	for _, stop = range []string{"max_tokens", "refusal", "schema_enforcement_failed"} {
		if got, err := c.CompleteJSON(t.Context(), request); !errors.Is(err, ErrUnusable) || got.CostUSD == 0 {
			t.Errorf("%s deveria falhar com o custo: %+v, %v", stop, got, err)
		}
	}

	stop = "limite"
	var api *APIError
	if _, err := c.CompleteJSON(t.Context(), request); !errors.As(err, &api) || !api.SpendLimit() || calls != 1 {
		t.Errorf("limite de gasto: %v em %d chamadas", err, calls)
	}

	other := request
	other.Models = []string{"modelo-sem-preco"}
	if _, err := c.CompleteJSON(t.Context(), other); err == nil {
		t.Error("modelo sem preço passaria por fora do teto diário")
	}
}

func TestClaudeCostAboveLongPrompt(t *testing.T) {
	if got := claudeCost(200_000, 1_000); math.Abs(got-0.1025) > 1e-12 {
		t.Errorf("custo = %v", got)
	}
}
