package spool

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/brexcodelabs/chronomem/internal/client"
)

func add(t *testing.T, s *Spool, key string) {
	t.Helper()
	if err := s.Add(Entry{Agent: "codex", NativeSession: "s", Episode: client.Episode{IdempotencyKey: strings.Repeat(key, 64), OccurredAt: time.Now()}}); err != nil {
		t.Fatal(err)
	}
}

func counting(t *testing.T) (Sender, *atomic.Int32) {
	t.Helper()
	var got atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/episodes" {
			got.Add(1)
		}
		_, _ = w.Write([]byte(`{"ctx":"x"}`))
	}))
	t.Cleanup(srv.Close)
	return func(string) (*client.API, error) { return client.NewAPI(srv.URL, "t"), nil }, &got
}

func TestConcurrentFlushSendsOnce(t *testing.T) {
	s := New(t.TempDir())
	for _, key := range strings.Split("0123456789abcdef", "") {
		add(t, s, key)
	}
	sender, got := counting(t)
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			if _, err := s.Flush(t.Context(), sender); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if st, err := s.Status(); err != nil || got.Load() != 16 || st.Sent != 16 || st.Pending != 0 {
		t.Errorf("%d envios, %+v, %v", got.Load(), st, err)
	}
}

func TestAbandonedClaimIsRecovered(t *testing.T) {
	s := New(t.TempDir())
	add(t, s, "a")
	names, err := s.names("pending")
	if err != nil || !s.claim(names[0]) {
		t.Fatal("não reservou", err)
	}
	sender, got := counting(t)
	if _, err := s.Flush(t.Context(), sender); err != nil || got.Load() != 0 {
		t.Fatalf("reserva recente foi ignorada: %d, %v", got.Load(), err)
	}
	s.now = func() time.Time { return time.Now().Add(time.Minute) }
	if _, err := s.Flush(t.Context(), sender); err != nil || got.Load() != 1 {
		t.Fatalf("reserva abandonada não voltou: %d, %v", got.Load(), err)
	}
}

func TestBackoffAndCorruptedFile(t *testing.T) {
	s := New(t.TempDir())
	add(t, s, "a")
	if err := os.WriteFile(filepath.Join(s.folder("pending"), "0.json"), []byte("{cortado"), 0o600); err != nil {
		t.Fatal(err)
	}
	calls := 0
	broken := func(string) (*client.API, error) { calls++; return nil, errors.New("sem token") }
	for range 3 { // só a primeira tenta: as outras respeitam a espera
		if _, err := s.Flush(t.Context(), broken); err != nil {
			t.Fatal(err)
		}
	}
	if st, err := s.Status(); err != nil || calls != 1 || st.Pending != 1 || st.Failed != 1 || st.LastError != "sem token" {
		t.Errorf("%d tentativas, %+v, %v", calls, st, err)
	}
}

// O token vencido de um agente não segura os episódios dos outros.
func TestRefusedTokenStopsOnlyItsAgent(t *testing.T) {
	s := New(t.TempDir())
	add(t, s, "a")
	add(t, s, "b")
	if err := s.Add(Entry{Agent: "claude-code", NativeSession: "s", Episode: client.Episode{IdempotencyKey: strings.Repeat("c", 64), OccurredAt: time.Now()}}); err != nil {
		t.Fatal(err)
	}
	good, got := counting(t)
	calls := 0
	refused := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { calls++; w.WriteHeader(http.StatusUnauthorized) }))
	defer refused.Close()
	count, err := s.Flush(t.Context(), func(agent string) (*client.API, error) {
		if agent == "codex" {
			return client.NewAPI(refused.URL, "vencido"), nil
		}
		return good(agent)
	})
	if st, _ := s.Status(); count != 1 || err == nil || calls != 1 || got.Load() != 1 || st.Pending != 2 {
		t.Errorf("enviados %d, chamadas recusadas %d, %+v, %v", count, calls, st, err)
	}
}
