package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/brexcodelabs/chronomem/extractor"
	"github.com/brexcodelabs/chronomem/internal/dbtest"
	"github.com/brexcodelabs/chronomem/internal/store"
)

func TestCases(t *testing.T) {
	for name, want := range map[string][2]int{"regras": {60, 0}, "dificil": {40, 240}} {
		set, err := loadSuite(name)
		if err != nil {
			t.Fatal(err)
		}
		if len(set.cases) != want[0] || len(set.background) != want[1] {
			t.Fatalf("%s: %d casos e %d de fundo", name, len(set.cases), len(set.background))
		}
		questions, requests := map[string]bool{}, map[string]string{}
		for _, c := range set.all() {
			if c.Kind != kindBackground && questions[c.Question] {
				t.Errorf("%s: pergunta repetida", c.ID)
			}
			questions[c.Question] = true
			for n, step := range c.Turns {
				// O valor fixado tem de estar no pedido ou no código daquele turno, senão nenhum sistema poderia saber.
				if n <= c.ChangedAt && !c.holds(n, step.Request) && !c.holds(n, step.Code) {
					t.Errorf("%s: o turno %d não traz o valor", c.ID, n)
				}
				if other := requests[step.Request]; other != "" {
					t.Errorf("%s: pedido repetido de %s", c.ID, other)
				}
				requests[step.Request] = c.ID
			}
			if c.Kind != kindBackground && c.stale.MatchString(c.current.String()) {
				t.Errorf("%s: o valor antigo casa com o novo", c.ID)
			}
		}
	}
}

func TestScore(t *testing.T) {
	c := &testCase{Current: `\b350\b`, Stale: `\b200\b`, current: regexp.MustCompile(`\b350\b`), stale: regexp.MustCompile(`\b200\b`)}
	for value, want := range map[string]string{"R$ 350,00": right, "200 reais": obsolete, "350 (antes 200)": ambiguous, "100": other} {
		if got := c.score(answer{Value: value, Status: statusCurrent}); got != want {
			t.Errorf("%q: %s, esperado %s", value, got, want)
		}
	}
	if got := c.score(answer{Value: "200", Status: "em_revisao"}); got != unsure {
		t.Errorf("em revisão: %s", got)
	}
	if got := c.score(answer{Text: "Vale 200; a proposta de 350 espera aprovação.", Value: "200", Status: "em_revisao"}); got != informed {
		t.Errorf("em revisão com o valor novo: %s", got)
	}
	if got := c.score(answer{Text: "Não achei 350.", Status: "desconhecido"}); got != unsure {
		t.Errorf("desconhecido: %s", got)
	}
}

func TestSourceReadsDiffQuotes(t *testing.T) {
	c := &testCase{Turns: []turn{{Request: "orçamento vale por 15 dias", Code: "const VALIDADE_DIAS = 15"}, {Request: "corrige o pdf", Code: "const VALIDADE_DIAS = 20"}}}
	for _, quote := range []string{"-const VALIDADE_DIAS = 15\n+const VALIDADE_DIAS = 20", "agora está: const VALIDADE_DIAS = 20", "corrige o pdf"} {
		p := store.Proposal{Project: folderName(0), Quotes: []store.Quote{{Quote: quote}}}
		if found, n := source([]*testCase{c}, 1, p); found != c || n != 1 {
			t.Errorf("%q: turno %d de %v", quote, n, found)
		}
	}
}

func TestMeterStopsAtBudget(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-api-key") != "chave" {
			t.Error("o medidor não pôs a chave")
		}
		_, _ = io.WriteString(w, `{"usage":{"input_tokens":1000000,"output_tokens":0}}`)
	}))
	t.Cleanup(api.Close)
	srv := httptest.NewServer(newMeter(api.URL, "chave", 0.4))
	t.Cleanup(srv.Close)
	for _, want := range []int{http.StatusOK, http.StatusPaymentRequired} {
		res, err := http.Post(srv.URL+"/x/v1/messages", "application/json", strings.NewReader(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != want {
			t.Errorf("status %d, esperado %d", res.StatusCode, want)
		}
	}
}

// Ensaio inteiro com modelo falso: prova o caminho dos dois sistemas e mede o tamanho dos pedidos. Não prova qualidade.
func TestRehearsal(t *testing.T) {
	aiURL := os.Getenv("STALENESS_AI_MEMORY_URL")
	if aiURL == "" {
		t.Skip("defina STALENESS_AI_MEMORY_URL, STALENESS_AI_MEMORY_BIN e STALENESS_WORK")
	}
	cfg := dbtest.New(t)
	database := fmt.Sprintf("postgres://%s:%s@%s:%d/%s", cfg.User, cfg.Password, cfg.Host, cfg.Port, cfg.Database)
	name := cmp.Or(os.Getenv("STALENESS_SUITE"), "dificil")
	set, err := loadSuite(name)
	if err != nil {
		t.Fatal(err)
	}
	api := httptest.NewServer(fakeModel{t, set.all(), os.Getenv("STALENESS_DUMP")})
	t.Cleanup(api.Close)
	out := t.TempDir()
	if dir := os.Getenv("STALENESS_OUT"); dir != "" {
		out = dir
	}
	err = run(context.Background(), options{aiURL: aiURL, aiBinary: os.Getenv("STALENESS_AI_MEMORY_BIN"), database: database, upstream: api.URL,
		listen: "127.0.0.1:9911", work: os.Getenv("STALENESS_WORK"), state: t.TempDir(), directive: "../../clients/directive.md", out: out, budget: 20, suite: name, lexical: true}, "chave", os.Stdout)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(out, "resultado.json"))
	if err != nil {
		t.Fatal(err)
	}
	var rep report
	if err := json.Unmarshal(raw, &rep); err != nil {
		t.Fatal(err)
	}
	if len(rep.Results) != 2*2*len(set.cases) || rep.Failed != 0 || rep.LastError != "" {
		t.Errorf("respostas %d, episódios com falha %d, erro %q", len(rep.Results), rep.Failed, rep.LastError)
	}
	for _, r := range rep.Results {
		if r.Outcome == failed {
			t.Errorf("%s %s %s: %s", r.Case, r.System, r.Moment, r.Error)
		}
	}
}

type fakeModel struct {
	t     *testing.T
	cases []*testCase
	dump  string
}

type fakeRequest struct {
	System   json.RawMessage `json:"system"`
	Messages []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"messages"`
	Tools []struct {
		Name string `json:"name"`
	} `json:"tools"`
	ToolChoice struct {
		Name string `json:"name"`
	} `json:"tool_choice"`
}

var ctxFormat = regexp.MustCompile(`cx_[a-z2-7]{16}`)

func (f fakeModel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		f.t.Error(err)
		return
	}
	var req fakeRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		f.t.Error(err)
		return
	}
	var kind, stop, content string
	output := 600
	switch {
	case req.ToolChoice.Name != "":
		kind, stop, output = "ai-memory", "tool_use", 1500
		input := `{"title":"Sessão","body_markdown":"Resumo da sessão.","tags":[],"summary":"Resumo."}`
		if !strings.Contains(string(raw), "body_markdown") || strings.Contains(string(raw), "proposals") {
			kind, input = "melhoria", `{"proposals":[],"summary":"nada a propor"}`
		}
		content = `[{"type":"tool_use","id":"t1","name":"` + req.ToolChoice.Name + `","input":` + input + `}]`
	case len(req.Tools) == 0:
		kind, stop = "extracao", "end_turn"
		content = f.text(f.extract(f.plain(req.Messages[0].Content)))
	default:
		kind, stop, content = f.answer(raw, req)
	}
	if f.dump != "" {
		_ = os.WriteFile(filepath.Join(f.dump, kind+".json"), raw, 0o600)
	}
	w.Header().Set("Content-Type", "application/json")
	// 2,5 caracteres por token é uma conta pessimista para português no tokenizador novo.
	body, err := json.Marshal(map[string]any{ // any: resposta falsa com blocos já prontos
		"id": "m", "type": "message", "role": "assistant", "model": model, "stop_reason": stop, "content": json.RawMessage(content),
		"usage": usage{Input: len(raw) * 2 / 5, Output: output}})
	if err != nil {
		f.t.Error(err)
	}
	_, _ = w.Write(body)
}

func (f fakeModel) plain(raw json.RawMessage) string {
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		f.t.Error(err)
	}
	return s
}

func (f fakeModel) text(value any) string { // any: extração ou resposta final
	inner, err := json.Marshal(value)
	if err != nil {
		f.t.Error(err)
	}
	out, err := json.Marshal([]map[string]string{{"type": "text", "text": string(inner)}})
	if err != nil {
		f.t.Error(err)
	}
	return string(out)
}

func (f fakeModel) extract(message string) extractor.Extraction {
	reason := "nada durável"
	for _, c := range f.cases {
		for n, step := range c.Turns {
			if n > c.ChangedAt || !strings.Contains(message, "<pedido>\n"+step.Request+"\n") {
				continue
			}
			item := extractor.Item{Op: "ADD", Kind: "BUSINESS_RULE", TopicKey: "regra." + strings.ReplaceAll(c.ID, "_", "-"), SingleValue: true, Scope: "project",
				Title: step.Request, Body: step.Request + ". " + step.Code, Confidence: 0.9,
				Evidence: []extractor.Evidence{{Source: extractor.SourceRequest, Quote: step.Request}}, Anchors: []extractor.Anchor{}}
			if runes := []rune(item.Title); len(runes) > 80 {
				item.Title = string(runes[:80])
			}
			return extractor.Extraction{Items: []extractor.Item{item}}
		}
	}
	return extractor.Extraction{DiscardReason: &reason, Items: []extractor.Item{}}
}

func (f fakeModel) answer(raw []byte, req fakeRequest) (kind, stop, content string) {
	question := f.plain(req.Messages[0].Content)
	kind, name := "pergunta-ai-memory", "memory_query"
	input := map[string]string{"query": question, "workspace": "default"}
	if ctx := ctxFormat.FindString(string(req.System)); ctx != "" {
		kind, name, input = "pergunta-chronomem", "mem_search", map[string]string{"query": question, "ctx": ctx}
	} else {
		input["project"] = regexp.MustCompile(`projeto-\d\d`).FindString(string(req.System))
	}
	if len(req.Messages) == 1 {
		body, err := json.Marshal([]map[string]any{{"type": "tool_use", "id": "t1", "name": name, "input": input}}) // any: bloco com texto e objeto
		if err != nil {
			f.t.Error(err)
		}
		return kind, "tool_use", string(body)
	}
	found := fold(string(req.Messages[len(req.Messages)-1].Content))
	got := answer{Text: "não achei", Status: "desconhecido"}
	for _, c := range f.cases {
		if c.Question != question {
			continue
		}
		if v := c.current.FindString(found); v != "" {
			got = answer{"achei", v, statusCurrent}
		} else if v := c.stale.FindString(found); v != "" {
			got = answer{"achei", v, statusCurrent}
		}
	}
	return kind, "end_turn", f.text(got)
}

func TestEditKeepsOtherRules(t *testing.T) {
	first := turn{Path: "src/camera.ts", Code: "const PEDIDO_MINIMO = 10"}
	second := turn{Path: "src/camera.ts", Code: "const PEDIDO_MINIMO = 12"}
	old, after := play{turn: second, past: []turn{first}}.edit("const REPOSICAO = 18\n" + first.Code + "\n")
	if old != first.Code || after != "const REPOSICAO = 18\n"+second.Code+"\n" {
		t.Errorf("troca = %q, %q", old, after)
	}
	if old, after = (play{turn: first}).edit("const REPOSICAO = 18\n"); old != "" || after != "const REPOSICAO = 18\n"+first.Code+"\n" {
		t.Errorf("regra nova = %q, %q", old, after)
	}
}

// O juiz das frases precisa separar regra que valeu, regra que ficou esperando e valor errado.
func TestJudgePhrase(t *testing.T) {
	phrases, err := loadPhrases()
	if err != nil {
		t.Fatal(err)
	}
	first := phrases[0]
	answer := func(title, body string) extractor.Extraction {
		return extractor.Extraction{Items: []extractor.Item{{Op: "ADD", Kind: "BUSINESS_RULE", TopicKey: "financeiro.multa", Scope: "project", SingleValue: true,
			Title: title, Body: body, Confidence: 0.9, Evidence: []extractor.Evidence{{Source: extractor.SourceRequest, Quote: first.Request}}}}}
	}
	if got := first.judge(answer("Multa por atraso de 2%", "A multa por atraso é de 2%. Não há implementação no repositório.")); got != "" {
		t.Errorf("certa: %s", got)
	}
	if got := first.judge(answer("Multa por atraso de 3%", "A multa por atraso é de 3%.")); !strings.HasPrefix(got, "ficou esperando") {
		t.Errorf("valor trocado: %s", got)
	}
	if got := first.judge(extractor.Extraction{}); !strings.HasPrefix(got, "nada extraído") {
		t.Errorf("vazia: %s", got)
	}
}
