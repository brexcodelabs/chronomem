// Package worker transforma episódios em propostas de memória, um por vez.
package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/brexcodelabs/chronomem/extractor"
	"github.com/brexcodelabs/chronomem/internal/llm"
	"github.com/brexcodelabs/chronomem/internal/store"
)

const (
	DailyBudget = 0.50 // dólares em 24 horas

	jobTimeout    = 4 * time.Minute
	idleWait      = time.Minute // rede de segurança: episódio novo chega por aviso
	pausedWait    = 5 * time.Minute
	blockedWait   = 30 * time.Minute
	privacyTTL    = 6 * time.Hour
	housekeeping  = time.Hour
	pendingMaxAge = 14 * 24 * time.Hour
	maxAttempts   = 8
	builtAttempts = 3 // depois disso as regras entram sem o inventário: perder a segunda leitura não pode custar a primeira
)

var retryWaits = []time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute, 2 * time.Hour}

type Completer interface {
	CompleteJSON(ctx context.Context, r llm.Request) (llm.Completion, error)
}

// Model é um provedor que publica quais endpoints não retêm dados, como o OpenRouter.
type Model interface {
	Completer
	ZDREndpoints(ctx context.Context) ([]llm.Endpoint, error)
}

type Worker struct {
	store  *store.Store
	model  Completer
	zdr    Model // nil na API do Claude, que não publica a retenção: usá-la é escolha de quem configura a chave
	models []string
	log    *slog.Logger
	budget float64

	privacyChecked time.Time
	cleaned        time.Time

	mu     sync.Mutex
	paused string
}

func New(st *store.Store, model Model, log *slog.Logger) *Worker {
	return &Worker{store: st, model: model, zdr: model, models: extractor.Models, log: log, budget: DailyBudget}
}

// NewClaude usa a API do Claude direto, sem a conferência de retenção que New faz.
func NewClaude(st *store.Store, model Completer, log *slog.Logger) *Worker {
	return &Worker{store: st, model: model, models: []string{llm.ClaudeModel}, log: log, budget: DailyBudget}
}

// Paused devolve o motivo da parada, ou vazio. O painel mostra esse texto.
func (w *Worker) Paused() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.paused
}

// Run só volta quando ctx termina.
func (w *Worker) Run(ctx context.Context) {
	for ctx.Err() == nil {
		wait := w.step(ctx)
		if wait == 0 {
			continue
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
		case <-timer.C:
		case <-w.wake(wait):
		}
		timer.Stop()
	}
}

// Durante uma pausa, episódio novo não acorda o worker: ele só bateria no mesmo problema.
func (w *Worker) wake(wait time.Duration) <-chan struct{} {
	if wait == idleWait {
		return w.store.Queued()
	}
	return nil
}

// step faz uma unidade de trabalho e diz quanto esperar até a próxima.
func (w *Worker) step(ctx context.Context) time.Duration {
	if time.Since(w.cleaned) >= housekeeping {
		if n, err := w.store.ExpirePending(ctx, pendingMaxAge); err != nil {
			w.log.ErrorContext(ctx, "expirar pendências", "erro", err)
		} else {
			w.cleaned = time.Now()
			if n > 0 {
				w.log.InfoContext(ctx, "pendências expiradas", "total", n)
			}
		}
	}
	if err := w.ready(ctx); err != nil {
		w.pause(ctx, err)
		return pausedWait
	}
	job, err := w.store.ClaimEpisode(ctx)
	if err != nil {
		w.pause(ctx, err)
		return pausedWait
	}
	w.pause(ctx, nil)
	if job == nil {
		return idleWait
	}
	if err := w.process(ctx, job); err != nil {
		w.log.ErrorContext(ctx, "extração", "episodio", job.EpisodeID, "erro", err)
		return time.Second // o banco falhou; a reserva vence sozinha
	}
	return 0
}

func (w *Worker) pause(ctx context.Context, cause error) {
	if ctx.Err() != nil {
		return
	}
	text := ""
	if cause != nil {
		text = cause.Error()
	}
	w.mu.Lock()
	changed := w.paused != text
	w.paused = text
	w.mu.Unlock()
	if changed && cause != nil {
		w.log.WarnContext(ctx, "extração pausada", "motivo", text)
	} else if changed {
		w.log.InfoContext(ctx, "extração retomada")
	}
}

// ready barra qualquer envio pelo OpenRouter antes de confirmar que todo modelo tem endpoint sem retenção, e segura o gasto do dia.
func (w *Worker) ready(ctx context.Context) error {
	if w.zdr != nil && time.Since(w.privacyChecked) >= privacyTTL {
		endpoints, err := w.zdr.ZDREndpoints(ctx)
		if err != nil {
			return fmt.Errorf("conferir privacidade dos modelos: %w", err)
		}
		for _, model := range w.models {
			if len(llm.StrictProviders(endpoints, model)) == 0 {
				return fmt.Errorf("%s não tem endpoint sem retenção de dados e com schema estrito", model)
			}
		}
		w.privacyChecked = time.Now()
	}
	spent, err := w.store.SpentLastDay(ctx)
	if err != nil {
		return err
	}
	if spent >= w.budget {
		return fmt.Errorf("teto de US$ %.2f em 24 horas atingido", w.budget)
	}
	return nil
}

func (w *Worker) process(ctx context.Context, job *store.Job) error {
	callCtx, cancel := context.WithTimeout(ctx, jobTimeout)
	defer cancel()
	read, err := w.read(callCtx, job)
	// O resultado precisa ser gravado mesmo se o servidor estiver encerrando.
	save := context.WithoutCancel(ctx)
	if ctx.Err() != nil && err != nil {
		return w.store.PostponeEpisode(save, job, 0, false, "servidor reiniciado durante a extração")
	}
	if err != nil {
		return w.postpone(save, job, err)
	}
	if err := w.store.ApplyExtraction(save, job, read.items, strings.Join(read.notes, "\n")); err != nil {
		return errors.Join(err, w.postpone(save, job, err))
	}
	w.log.InfoContext(ctx, "episódio extraído", "episodio", job.EpisodeID, "itens", len(read.items), "recusados", read.dropped)
	return nil
}

type reading struct {
	items   []extractor.Item
	notes   []string
	dropped int
}

func (r *reading) add(out extractor.Extraction, kept []extractor.Item, dropped []error) {
	if out.DiscardReason != nil {
		r.notes = append(r.notes, *out.DiscardReason)
	}
	for _, reason := range dropped {
		r.notes = append(r.notes, reason.Error())
	}
	r.items = append(r.items, kept...)
	r.dropped += len(dropped)
}

// read faz as duas leituras do turno: primeiro as regras e, se houve código, o que foi construído.
func (w *Worker) read(ctx context.Context, job *store.Job) (reading, error) {
	var r reading
	request, err := extractor.Request(w.models, job.Episode)
	if err != nil {
		return r, err
	}
	out, err := w.extract(ctx, job, request)
	if err != nil {
		return r, err
	}
	kept, dropped := extractor.Verify(out, job.Episode)
	r.add(out, kept, dropped)
	if !job.Episode.Builds() {
		return r, nil
	}
	recorded := job.Episode.Record(kept)
	if request, err = extractor.BuiltRequest(w.models, recorded); err != nil {
		return r, err
	}
	out, err = w.extract(ctx, job, request)
	switch {
	case err == nil:
		kept, dropped = extractor.VerifyBuilt(out, recorded)
		r.add(out, kept, dropped)
	case errors.Is(err, llm.ErrUnusable) || job.Attempts >= builtAttempts:
		r.notes = append(r.notes, "construção não lida: "+err.Error())
	default:
		return r, err
	}
	return r, nil
}

// extract tenta a lista inteira de modelos; se a resposta não servir, repete uma vez só com a reserva.
func (w *Worker) extract(ctx context.Context, job *store.Job, request llm.Request) (extractor.Extraction, error) {
	out, err := w.call(ctx, job, request)
	if errors.Is(err, llm.ErrUnusable) && len(w.models) > 1 {
		request.Models = w.models[1:]
		out, err = w.call(ctx, job, request)
	}
	return out, err
}

func (w *Worker) call(ctx context.Context, job *store.Job, request llm.Request) (extractor.Extraction, error) {
	start := time.Now()
	done, err := w.model.CompleteJSON(ctx, request)
	if err == nil || errors.Is(err, llm.ErrUnusable) {
		if saveErr := w.store.RecordCall(context.WithoutCancel(ctx), job.EpisodeID, done, time.Since(start)); saveErr != nil {
			return extractor.Extraction{}, saveErr // sem o custo gravado, o teto diário não protege
		}
	}
	if err != nil {
		return extractor.Extraction{}, err
	}
	out, err := extractor.Decode(done.Content)
	if err != nil {
		return extractor.Extraction{}, fmt.Errorf("%w: %w", llm.ErrUnusable, err)
	}
	return out, nil
}

func (w *Worker) postpone(ctx context.Context, job *store.Job, cause error) error {
	var api *llm.APIError
	status := 0
	if errors.As(cause, &api) {
		status = api.Status
		switch {
		case api.SpendLimit():
			status = http.StatusPaymentRequired
		case w.zdr == nil && status == http.StatusBadRequest:
			// A API do Claude também responde 400 no limite de gasto da conta, sem um código que separe os dois casos.
			status = http.StatusForbidden
		}
	}
	switch status {
	case http.StatusUnauthorized, http.StatusPaymentRequired, http.StatusNotFound:
		// Chave, saldo ou política da conta: todos os episódios falhariam igual, então nenhum é descartado.
		w.privacyChecked = time.Time{}
		return w.store.PostponeEpisode(ctx, job, blockedWait, false, cause.Error())
	case http.StatusForbidden:
		// Pode ser a conta ou a moderação recusando só este texto. Por isso conta tentativa: um texto recusado não trava o projeto para sempre.
		w.privacyChecked = time.Time{}
		if job.Attempts >= maxAttempts {
			return w.store.FailEpisode(ctx, job, cause.Error())
		}
		return w.store.PostponeEpisode(ctx, job, blockedWait, true, cause.Error())
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
		return w.store.FailEpisode(ctx, job, cause.Error())
	}
	var db *pgconn.PgError
	if errors.As(cause, &db) && (strings.HasPrefix(db.Code, "22") || strings.HasPrefix(db.Code, "23")) {
		return w.store.FailEpisode(ctx, job, cause.Error()) // dado que o banco recusa agora será recusado sempre
	}
	if errors.Is(cause, llm.ErrUnusable) || job.Attempts >= maxAttempts {
		return w.store.FailEpisode(ctx, job, cause.Error())
	}
	wait := retryWaits[min(job.Attempts-1, len(retryWaits)-1)]
	return w.store.PostponeEpisode(ctx, job, wait+rand.N(wait/4), true, cause.Error())
}
