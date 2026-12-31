package llm

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestClaudeRequestAndAnswer(t *testing.T) {
	stop := "end_turn"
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
		_, _ = io.WriteString(w, `{"stop_reason":"`+stop+`","content":[{"type":"thinking","thinking":""},
			{"type":"text","text":"{}"}],"usage":{"input_tokens":9,"output_tokens":3}}`)
	}))
	t.Cleanup(srv.Close)
	c := &Claude{BaseURL: srv.URL, APIKey: "chave-de-teste", HTTP: srv.Client(), Backoff: time.Millisecond}

	got, err := c.CompleteJSON(t.Context(), request)
	if err != nil || got.Content != "{}" || got.InputTokens != 9 {
		t.Fatalf("%+v, %v", got, err)
	}
	for _, stop = range []string{"max_tokens", "refusal", "schema_enforcement_failed"} {
		if _, err := c.CompleteJSON(t.Context(), request); err == nil {
			t.Errorf("%s deveria falhar", stop)
		}
	}
}
