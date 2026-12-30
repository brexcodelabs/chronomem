package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	apiVersion = "2026-10-21"

	// Tabela do claude-haiku-5-5 em dólares por milhão de tokens, para pedidos de até 100 mil tokens.
	inputPrice, outputPrice = 0.10, 0.50
	longPrompt, longFactor  = 100_000, 5
	cacheWrite, cacheRead   = 1.25, 0.10
)

type usage struct {
	Input      int `json:"input_tokens"`
	Output     int `json:"output_tokens"`
	CacheWrite int `json:"cache_creation_input_tokens"`
	CacheRead  int `json:"cache_read_input_tokens"`
}

func (u usage) cost() float64 {
	total := (float64(u.Input)+cacheWrite*float64(u.CacheWrite)+cacheRead*float64(u.CacheRead))*inputPrice + float64(u.Output)*outputPrice
	if u.Input+u.CacheWrite+u.CacheRead > longPrompt {
		total *= longFactor
	}
	return total / 1e6
}

type tally struct {
	Calls    int     `json:"chamadas"`
	Errors   int     `json:"erros"`
	Usage    usage   `json:"tokens"`
	Cost     float64 `json:"custo_usd"`
	inFlight int
	last     time.Time
}

// meter fica entre os dois sistemas e a API: só ele tem a chave, soma o gasto de cada parte e corta no teto.
type meter struct {
	upstream string
	key      string
	budget   float64
	http     *http.Client

	mu      sync.Mutex
	parts   map[string]*tally
	lastErr string
}

func newMeter(upstream, key string, budget float64) *meter {
	return &meter{upstream: upstream, key: key, budget: budget, http: &http.Client{Timeout: 3 * time.Minute}, parts: map[string]*tally{}}
}

func (m *meter) part(name string) *tally {
	if m.parts[name] == nil {
		m.parts[name] = &tally{}
	}
	return m.parts[name]
}

func (m *meter) spentLocked() float64 {
	total := 0.0
	for _, t := range m.parts {
		total += t.Cost
	}
	return total
}

func (m *meter) snapshot() (map[string]tally, float64, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]tally{}
	for name, t := range m.parts {
		out[name] = *t
	}
	return out, m.spentLocked(), m.lastErr
}

func (m *meter) idleFor(name string) time.Duration {
	m.mu.Lock()
	defer m.mu.Unlock()
	t := m.part(name)
	if t.inFlight > 0 {
		return 0
	}
	return time.Since(t.last)
}

// ServeHTTP recebe /<parte>/v1/messages.
func (m *meter) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name, route, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	if r.Method != http.MethodPost || route != "v1/messages" {
		http.Error(w, `{"type":"error","error":{"type":"not_found_error","message":"rota não usada no teste"}}`, http.StatusNotFound)
		return
	}
	m.mu.Lock()
	over := m.spentLocked() >= m.budget
	if !over {
		m.part(name).inFlight++
	}
	m.mu.Unlock()
	if over {
		http.Error(w, `{"type":"error","error":{"type":"billing_error","message":"teto de gasto do teste atingido"}}`, http.StatusPaymentRequired)
		return
	}
	status, body, used, err := m.forward(r)
	m.mu.Lock()
	t := m.part(name)
	t.inFlight--
	t.last = time.Now()
	t.Calls++
	t.Cost += used.cost()
	t.Usage.Input += used.Input
	t.Usage.Output += used.Output
	t.Usage.CacheWrite += used.CacheWrite
	t.Usage.CacheRead += used.CacheRead
	if err != nil {
		t.Errors++
		m.lastErr = name + ": " + err.Error()
	}
	m.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func (m *meter) forward(r *http.Request) (status int, body []byte, used usage, err error) {
	fail := func(err error) (int, []byte, usage, error) {
		return http.StatusBadGateway, []byte(`{"type":"error","error":{"type":"api_error","message":"falha no medidor"}}`), usage{}, err
	}
	in, err := io.ReadAll(io.LimitReader(r.Body, 8<<20))
	if err != nil {
		return fail(err)
	}
	var head struct {
		Stream bool `json:"stream"`
	}
	if err := json.Unmarshal(in, &head); err != nil {
		return fail(err)
	}
	if head.Stream {
		return fail(errors.New("resposta em fluxo não é medida")) // sem a contagem, o teto não valeria
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, m.upstream+"/v1/messages", bytes.NewReader(in))
	if err != nil {
		return fail(err)
	}
	version := r.Header.Get("anthropic-version")
	if version == "" {
		version = apiVersion
	}
	req.Header.Set("content-type", "application/json")
	req.Header.Set("anthropic-version", version)
	if beta := r.Header.Get("anthropic-beta"); beta != "" {
		req.Header.Set("anthropic-beta", beta)
	}
	req.Header.Set("x-api-key", m.key)
	res, err := m.http.Do(req)
	if err != nil {
		return fail(err)
	}
	defer res.Body.Close()
	body, err = io.ReadAll(io.LimitReader(res.Body, 8<<20))
	if err != nil {
		return fail(err)
	}
	if res.StatusCode != http.StatusOK {
		return res.StatusCode, body, usage{}, fmt.Errorf("HTTP %d: %.300s", res.StatusCode, body)
	}
	var out struct {
		Usage usage `json:"usage"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return fail(err)
	}
	return res.StatusCode, body, out.Usage, nil
}
