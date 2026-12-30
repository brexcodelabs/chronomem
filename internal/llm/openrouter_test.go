package llm

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func testClient(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return &Client{BaseURL: srv.URL, APIKey: "chave-de-teste", HTTP: srv.Client(), Backoff: time.Millisecond}
}

var request = Request{Models: []string{"anthropic/claude-haiku-5.5"}, System: "s", User: "u",
	SchemaName: "memory_extraction", Schema: json.RawMessage(`{"type":"object"}`), MaxTokens: 1500}

const okBody = `{"model":"m","provider":"p","choices":[{"finish_reason":"stop","message":{"content":"{}"}}],
	"usage":{"prompt_tokens":10,"completion_tokens":2,"cost":0.00001}}`

func TestPrivacyIsAlwaysSent(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Provider       providerPrefs  `json:"provider"`
			ResponseFormat responseFormat `json:"response_format"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		p := body.Provider
		if p.DataCollection != "deny" || !p.ZDR || !p.RequireParameters || !p.AllowFallbacks {
			t.Errorf("privacidade ausente: %+v", p)
		}
		if !body.ResponseFormat.JSONSchema.Strict || r.Header.Get("Authorization") != "Bearer chave-de-teste" {
			t.Error("schema estrito ou autorização ausente")
		}
		_, _ = io.WriteString(w, okBody)
	})
	got, err := c.CompleteJSON(t.Context(), request)
	if err != nil || got.Content != "{}" || got.InputTokens != 10 || got.CostUSD == 0 {
		t.Fatalf("%+v, %v", got, err)
	}
}

func TestRetryPolicy(t *testing.T) {
	cases := []struct {
		name      string
		responses []int // o último se repete
		body      string
		wantCalls int
		wantErr   bool
	}{
		{"recupera depois de 503", []int{503, 200}, okBody, 2, false},
		{"desiste após três", []int{429}, `{"error":{"message":"limite"}}`, 3, true},
		{"não repete 404 de roteamento", []int{404}, `{"error":{"code":404,"message":"nenhum endpoint"}}`, 1, true},
		{"erro 502 dentro de 200", []int{200}, `{"error":{"code":502,"message":"provedor caiu"}}`, 3, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			c := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
				status := tc.responses[min(calls, len(tc.responses)-1)]
				calls++
				w.WriteHeader(status)
				_, _ = io.WriteString(w, tc.body)
			})
			_, err := c.CompleteJSON(t.Context(), request)
			var apiErr *APIError
			if calls != tc.wantCalls || (err != nil) != tc.wantErr || (tc.wantErr && !errors.As(err, &apiErr)) {
				t.Fatalf("chamadas = %d, erro = %v", calls, err)
			}
		})
	}
}

func TestTruncatedAnswerIsRejected(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"choices":[{"finish_reason":"length","message":{"content":"{"}}]}`)
	})
	if _, err := c.CompleteJSON(t.Context(), request); err == nil {
		t.Fatal("resposta cortada deveria falhar")
	}
}

func TestTimeout(t *testing.T) {
	release := make(chan struct{})
	c := testClient(t, func(http.ResponseWriter, *http.Request) { <-release })
	t.Cleanup(func() { close(release) })
	c.HTTP.Timeout = 20 * time.Millisecond
	if _, err := c.ZDREndpoints(t.Context()); err == nil {
		t.Fatal("deveria expirar")
	}
}
