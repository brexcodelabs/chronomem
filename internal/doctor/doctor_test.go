package doctor

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/brexcodelabs/chronomem/extractor"
	"github.com/brexcodelabs/chronomem/internal/llm"
)

const answer = `{"discard_reason":null,"items":[{"op":"SUPERSEDE","target_ref":12,"kind":"BUSINESS_RULE",
"topic_key":"cobranca.multa","single_value":true,"scope":"project","title":"Multa a partir de R$ 100",
"body":"Multa de 2% a partir de R$ 100.","reason":null,"valid_from":null,"confidence":0.95,
"evidence":[{"source":"diff","quote":"if (valor >= 100) {"}],"anchors":[]}]}`

func fakeOpenRouter(t *testing.T, content string) *llm.Client {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /endpoints/zdr", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"data":[
			{"model_id":"openai/gpt-6-luna","provider_name":"A","supported_parameters":["structured_outputs"]},
			{"model_id":"anthropic/claude-haiku-5.5","provider_name":"B","supported_parameters":["max_tokens"]}]}`)
	})
	mux.HandleFunc("POST /chat/completions", func(w http.ResponseWriter, _ *http.Request) {
		text, err := json.Marshal(content)
		if err != nil {
			t.Error(err)
		}
		_, _ = io.WriteString(w, `{"provider":"A","choices":[{"finish_reason":"stop","message":{"content":`+string(text)+`}}]}`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return &llm.Client{BaseURL: srv.URL, APIKey: "k", HTTP: srv.Client(), Backoff: time.Millisecond}
}

func TestModels(t *testing.T) {
	results := Models(t.Context(), fakeOpenRouter(t, answer), extractor.Models)
	want := []Status{OK, OK, Failed}
	if len(results) != len(want) {
		t.Fatalf("%+v", results)
	}
	for i, status := range want {
		if results[i].Status != status {
			t.Errorf("%s = %s, esperado %s (%s)", results[i].Name, results[i].Status, status, results[i].Detail)
		}
	}
	if !Healthy(results) {
		t.Error("um modelo funcionando deveria bastar")
	}
	if Healthy(Models(t.Context(), fakeOpenRouter(t, `{"discard_reason":"x","items":[]}`), extractor.Models)) {
		t.Error("nenhuma extração correta deveria reprovar")
	}
}

func TestHealthy(t *testing.T) {
	if !Healthy([]Result{{"modelos", Skipped, ""}}) || Healthy([]Result{{"banco", Failed, ""}}) {
		t.Fatal("regra de saúde errada")
	}
}

func TestClaudeFailureIsNotHiddenByOpenRouter(t *testing.T) {
	results := []Result{{"extração openai/gpt-6-luna", OK, ""}, {"teste na API do Claude, claude-haiku-5-5", Failed, ""}}
	if Healthy(results) {
		t.Fatal("falha na API do Claude precisa reprovar")
	}
}
