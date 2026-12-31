// Package spool guarda episódios em disco até o servidor confirmar que recebeu. Nada se perde se a rede ou a máquina cair.
package spool

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/brexcodelabs/chronomem/internal/client"
	"github.com/brexcodelabs/chronomem/internal/snapshot"
)

const (
	sentRetention = 7 * 24 * time.Hour
	claimTimeout  = 30 * time.Second // bem acima do prazo de um hook: só passa disto quem morreu no meio do envio
)

// Espera entre tentativas; a última vale para todas as seguintes. Falha de rede nunca descarta o episódio.
var backoff = []time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute, 2 * time.Hour}

type Entry struct {
	Agent         string         `json:"agent"`
	NativeSession string         `json:"native_session"`
	Folder        client.Folder  `json:"folder"`
	Episode       client.Episode `json:"episode"` // Ctx fica vazio: é obtido na hora do envio
	Attempts      int            `json:"attempts"`
	NextAt        time.Time      `json:"next_at"`
	LastError     string         `json:"last_error,omitempty"`
}

type Spool struct {
	dir string
	now func() time.Time
}

func New(dir string) *Spool { return &Spool{dir, time.Now} }

func (s *Spool) folder(name string) string { return filepath.Join(s.dir, name) }

// Add só volta depois de o episódio estar no disco. O nome começa pela data para o envio sair em ordem.
func (s *Spool) Add(e Entry) error {
	body, err := json.Marshal(e)
	if err != nil {
		return err
	}
	name := fmt.Sprintf("%020d-%s.json", e.Episode.OccurredAt.UnixNano(), e.Episode.IdempotencyKey[:16])
	if err := snapshot.WriteFile(filepath.Join(s.folder("pending"), name), body, true); err != nil {
		return fmt.Errorf("guardar episódio: %w", err)
	}
	return nil
}

// Sender devolve o acesso ao servidor com o token do agente que gerou o episódio.
type Sender func(agent string) (*client.API, error)

type outcome int

const (
	sent    outcome = iota
	later           // falha do servidor: só este episódio espera
	halt            // rede: não adianta tentar os outros
	blocked         // token recusado ou no limite: só os episódios deste agente esperam
	refused         // o servidor recusou o conteúdo; repetir não muda nada
)

// Flush envia o que está na hora. Quando um envio funciona, o servidor voltou, e a fila inteira sai sem esperar.
func (s *Spool) Flush(ctx context.Context, sender Sender) (int, error) {
	if err := s.releaseAbandoned(); err != nil {
		return 0, err
	}
	names, err := s.names("pending")
	if err != nil {
		return 0, err
	}
	sessions := map[string]string{}
	stopped := map[string]bool{}
	var problems []error
	count := 0
	for _, onlyDue := range []bool{true, false} {
		if !onlyDue && count == 0 {
			break
		}
		for _, name := range names {
			if ctx.Err() != nil {
				return count, nil
			}
			e, err := s.load("pending", name)
			if errors.Is(err, fs.ErrNotExist) {
				continue // enviado por outro processo ou nesta mesma chamada
			}
			if err != nil {
				_ = s.move(name, "pending", "failed")
				continue
			}
			if stopped[e.Agent] || e.NextAt.After(s.now()) == onlyDue {
				continue
			}
			if !s.claim(name) {
				continue
			}
			result, sendErr := s.send(ctx, sender, e, sessions)
			target := "pending"
			switch result {
			case sent:
				count++
				target = "sent"
			case refused:
				e.LastError, target = sendErr.Error(), "failed"
			case blocked:
				e.LastError, stopped[e.Agent] = sendErr.Error(), true
				problems = append(problems, fmt.Errorf("%s: %w", e.Agent, sendErr))
			case later, halt:
				e.LastError = sendErr.Error()
				e.NextAt = s.now().Add(wait(e.Attempts))
				e.Attempts++
			}
			if result != sent {
				err = s.save("claimed", name, e)
			}
			if err := errors.Join(err, s.move(name, "claimed", target)); err != nil {
				return count, err
			}
			if result == halt {
				return count, errors.Join(append(problems, sendErr)...)
			}
		}
	}
	return count, errors.Join(append(problems, s.prune())...)
}

// claim reserva o episódio para este processo. Sem isso, três agentes terminando juntos enviariam a mesma fila três vezes
// e gastariam o limite do servidor.
func (s *Spool) claim(name string) bool {
	if err := os.MkdirAll(s.folder("claimed"), 0o700); err != nil {
		return false
	}
	file := filepath.Join(s.folder("pending"), name)
	// A data é renovada antes da troca para a reserva nunca parecer velha.
	return os.Chtimes(file, s.now(), s.now()) == nil && os.Rename(file, filepath.Join(s.folder("claimed"), name)) == nil
}

func (s *Spool) releaseAbandoned() error {
	names, err := s.names("claimed")
	if err != nil {
		return err
	}
	for _, name := range names {
		info, err := os.Stat(filepath.Join(s.folder("claimed"), name))
		if err != nil || s.now().Sub(info.ModTime()) < claimTimeout {
			continue
		}
		if err := s.move(name, "claimed", "pending"); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

func (s *Spool) send(ctx context.Context, sender Sender, e Entry, sessions map[string]string) (outcome, error) {
	api, err := sender(e.Agent)
	if err != nil {
		return later, err
	}
	key := e.Agent + "\x00" + e.NativeSession + "\x00" + e.Folder.Cwd
	if sessions[key] == "" {
		place, err := api.StartSession(ctx, e.NativeSession, e.Folder, nil)
		if err != nil {
			return classify(err), err
		}
		sessions[key] = place.Ctx
	}
	e.Episode.Ctx = sessions[key]
	if err := api.AddEpisode(ctx, e.Episode); err != nil {
		return classify(err), err
	}
	return sent, nil
}

func classify(err error) outcome {
	var status *client.StatusError
	switch {
	case !errors.As(err, &status):
		return halt
	case status.Status == http.StatusUnauthorized || status.Status == http.StatusTooManyRequests:
		return blocked
	case status.Status >= 500 || status.Status == http.StatusNotFound || status.Status == http.StatusRequestTimeout:
		return later // 404: a sessão expirou entre as duas chamadas, ou o endereço ainda não aponta para o servidor
	default:
		return refused
	}
}

func wait(attempts int) time.Duration {
	base := backoff[min(attempts, len(backoff)-1)]
	return base + rand.N(base/4) // espalha máquinas que caíram juntas
}

// Replay devolve à fila o que já foi enviado ou recusado, para repor um servidor restaurado de uma cópia antiga.
// A chave de idempotência evita duplicar.
func (s *Spool) Replay() (int, error) {
	count := 0
	for _, from := range []string{"sent", "failed"} {
		names, err := s.names(from)
		if err != nil {
			return count, err
		}
		for _, name := range names {
			e, err := s.load(from, name)
			if err != nil {
				continue // arquivo corrompido fica onde está
			}
			e.Attempts, e.NextAt, e.LastError = 0, time.Time{}, ""
			if err := errors.Join(s.save(from, name, e), s.move(name, from, "pending")); err != nil {
				return count, err
			}
			count++
		}
	}
	return count, nil
}

type Status struct {
	Pending, Sent, Failed int
	LastError             string
}

func (s *Spool) Status() (Status, error) {
	var out Status
	for name, target := range map[string]*int{"pending": &out.Pending, "claimed": &out.Pending, "sent": &out.Sent, "failed": &out.Failed} {
		names, err := s.names(name)
		if err != nil {
			return out, err
		}
		*target += len(names)
		if name == "sent" {
			continue
		}
		for _, file := range names {
			if e, err := s.load(name, file); err == nil {
				out.LastError = cmp.Or(e.LastError, out.LastError)
			}
		}
	}
	return out, nil
}

func (s *Spool) names(folder string) ([]string, error) {
	entries, err := os.ReadDir(s.folder(folder))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("ler fila: %w", err)
	}
	var out []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".json") {
			out = append(out, e.Name())
		}
	}
	slices.Sort(out)
	return out, nil
}

func (s *Spool) load(folder, name string) (Entry, error) {
	raw, err := os.ReadFile(filepath.Join(s.folder(folder), name))
	if err != nil {
		return Entry{}, err
	}
	var e Entry
	return e, json.Unmarshal(raw, &e)
}

func (s *Spool) save(folder, name string, e Entry) error {
	body, err := json.Marshal(e)
	if err != nil {
		return err
	}
	return snapshot.WriteFile(filepath.Join(s.folder(folder), name), body, true)
}

func (s *Spool) move(name, from, to string) error {
	if err := os.MkdirAll(s.folder(to), 0o700); err != nil {
		return err
	}
	target := filepath.Join(s.folder(to), name)
	if err := os.Rename(filepath.Join(s.folder(from), name), target); err != nil {
		return err
	}
	return os.Chtimes(target, s.now(), s.now())
}

func (s *Spool) prune() error {
	names, err := s.names("sent")
	if err != nil {
		return err
	}
	for _, name := range names {
		file := filepath.Join(s.folder("sent"), name)
		if info, err := os.Stat(file); err == nil && s.now().Sub(info.ModTime()) > sentRetention {
			if err := os.Remove(file); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
	}
	return nil
}
