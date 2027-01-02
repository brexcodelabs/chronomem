package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/brexcodelabs/chronomem/extractor"
	"github.com/brexcodelabs/chronomem/internal/llm"
)

const (
	extractionLease = 5 * time.Minute // maior que o prazo do worker: só vence se o processo morreu
	extractionTx    = 20 * time.Second
	maxFacts        = 40
	maxTopics       = 300
	maxChangedFiles = 200
	maxPromptText   = 64 << 10
	maxNote         = 2000
)

// Job é um episódio reservado para extração, já com os fatos que o modelo precisa comparar.
type Job struct {
	EpisodeID  string
	ProjectID  string
	ModuleID   string
	OccurredAt time.Time
	Attempts   int
	Episode    extractor.Episode
	// Unproven: o pedido veio colado ou foi ditado pelo modelo, então não prova que o usuário disse aquilo.
	Unproven bool
}

// ClaimEpisode reserva o próximo episódio. Cada projeto anda em ordem e um por vez: enquanto o mais antigo espera ou
// está em curso, os outros do mesmo projeto não saem. Devolve nil quando não há nada a fazer.
func (s *Store) ClaimEpisode(ctx context.Context) (*Job, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	var j Job
	var key string
	var pasted bool
	err := s.pool.QueryRow(ctx, `
		UPDATE episodes SET attempts = attempts + 1, next_attempt_at = now() + $1
		 WHERE id = (
		   SELECT q.id FROM episodes q
		    WHERE q.state = 'queued' AND q.next_attempt_at <= now()
		      AND NOT EXISTS (SELECT 1 FROM episodes p
		                       WHERE p.project_id = q.project_id AND p.state = 'queued' AND p.id <> q.id
		                         AND (p.next_attempt_at > now() OR (p.occurred_at, p.id) < (q.occurred_at, q.id)))
		    ORDER BY q.next_attempt_at, q.occurred_at, q.id LIMIT 1 FOR UPDATE SKIP LOCKED)
		RETURNING id::text, project_id::text, module_id::text, occurred_at, attempts, idempotency_key, intent_pasted,
		          user_intent, diff, assistant_final,
		          ARRAY(SELECT concat_ws(' ', f->>'status', f->>'path', '+' || (f->>'added'), '-' || (f->>'removed'))
		                  FROM jsonb_array_elements(CASE WHEN jsonb_typeof(diff_stat->'files') = 'array' THEN diff_stat->'files' ELSE '[]' END)
		                       WITH ORDINALITY AS x(f, n) ORDER BY n LIMIT $2)`, extractionLease, maxChangedFiles).
		Scan(&j.EpisodeID, &j.ProjectID, &j.ModuleID, &j.OccurredAt, &j.Attempts, &key, &pasted,
			&j.Episode.UserRequest, &j.Episode.Diff, &j.Episode.AssistantFinal, &j.Episode.ChangedFiles)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reservar episódio: %w", err)
	}
	j.Episode.OccurredAt = j.OccurredAt
	j.Unproven = pasted || strings.HasPrefix(key, modelKeyPrefix)
	j.Episode.UserRequest = clipBytes(j.Episode.UserRequest, maxPromptText)
	j.Episode.Diff = clipBytes(j.Episode.Diff, maxPromptText)
	j.Episode.AssistantFinal = clipBytes(j.Episode.AssistantFinal, maxPromptText)
	if err := s.loadFacts(ctx, &j); err != nil {
		return nil, err
	}
	return &j, nil
}

// loadFacts põe primeiro os fatos que a busca liga ao pedido; depois as regras e o que é mais novo.
func (s *Store) loadFacts(ctx context.Context, j *Job) error {
	rows, err := s.pool.Query(ctx, `
		SELECT m.ref, t.key, m.title, m.body, m.kind::text
		  FROM memory_items m JOIN topics t ON t.id = m.topic_id
		  LEFT JOIN mem_search($1, $3, p_module => $2, p_limit => 25) WITH ORDINALITY
		       AS f(ref, title, kind, origin, needs_review, token_cost, valid_from, score, found_by, n) ON f.ref = m.ref
		 WHERE m.project_id = $1 AND (m.module_id IS NULL OR m.module_id = $2) AND `+current+`
		 ORDER BY f.n NULLS LAST, (m.kind = 'BUSINESS_RULE') DESC, lower(m.valid_during) DESC, m.ref LIMIT $4`,
		j.ProjectID, j.ModuleID, clipBytes(j.Episode.UserRequest, 1000), maxFacts)
	if err != nil {
		return fmt.Errorf("ler fatos ativos: %w", err)
	}
	if j.Episode.ActiveFacts, err = pgx.CollectRows(rows, pgx.RowToStructByPos[extractor.ActiveFact]); err != nil {
		return fmt.Errorf("ler fatos ativos: %w", err)
	}
	rows, err = s.pool.Query(ctx, `SELECT key FROM topics WHERE project_id = $1 AND merged_into IS NULL ORDER BY key LIMIT $2`,
		j.ProjectID, maxTopics)
	if err != nil {
		return fmt.Errorf("ler assuntos: %w", err)
	}
	if j.Episode.ExistingTopics, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		return fmt.Errorf("ler assuntos: %w", err)
	}
	return nil
}

// origin devolve a origem mais fraca entre as citações: um fato vale tanto quanto a pior prova dele.
func (j *Job) origin(evidence []extractor.Evidence) string {
	weakest := "user_prompt"
	for _, ev := range evidence {
		switch j.source(ev) {
		case "assistant_claim":
			return "assistant_claim"
		case "code_diff":
			weakest = "code_diff"
		}
	}
	return weakest
}

func (j *Job) source(ev extractor.Evidence) string {
	switch {
	case ev.Source == extractor.SourceDiff:
		return "code_diff"
	case ev.Source == extractor.SourceRequest && !j.Unproven:
		return "user_prompt"
	}
	return "assistant_claim"
}

// ApplyExtraction grava os itens e encerra o episódio na mesma transação: ou tudo entra uma vez, ou nada entra.
func (s *Store) ApplyExtraction(ctx context.Context, j *Job, items []extractor.Item, note string) error {
	ctx, cancel := context.WithTimeout(ctx, extractionTx)
	defer cancel()
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE episodes SET state = 'extracted', extraction_note = nullif($2, '')
			WHERE id = $1 AND state = 'queued'`, j.EpisodeID, cleanNote(note))
		if err != nil {
			return fmt.Errorf("encerrar episódio: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return nil // outro processo terminou antes, depois de a reserva vencer
		}
		for i, item := range items {
			if err := j.apply(ctx, tx, item); err != nil {
				return fmt.Errorf("gravar item %d: %w", i, err)
			}
		}
		return nil
	})
}

// Os mesmos itens que approve_item encerra: o alvo e quem ocupa o assunto de valor único.
// Entra também o assunto parecido, que approve_item não encerra: sem a pessoa, o valor antigo e o novo ficariam valendo juntos.
const wouldReplace = `SELECT o.title, coalesce(o.topic_id = n.similar_topic, false) FROM memory_items n JOIN memory_items o ON o.project_id = n.project_id AND o.id <> n.id
	 WHERE n.id = $1 AND n.status = 'pending_approval' AND o.status = 'active' AND upper_inf(o.recorded_during) AND upper_inf(o.valid_during)
	   AND ((n.single_value AND o.topic_id = n.topic_id AND o.scope_key = n.scope_key) OR o.lineage_id = n.supersedes
	        OR (o.topic_id = n.similar_topic AND o.scope_key = n.scope_key))`

func (j *Job) apply(ctx context.Context, tx pgx.Tx, item extractor.Item) error {
	if j.Unproven {
		if known, err := j.repeats(ctx, tx, item); err != nil || known {
			return err
		}
	}
	dictated := false
	if !j.Unproven {
		if item, dictated = item.Dictate(j.Episode); !dictated {
			item, dictated = item.Order(j.Episode)
		}
	}
	origin := j.origin(item.Evidence)
	if dictated && item.Op == "CONTRADICTS" {
		item.Op = "SUPERSEDE" // o pedido diz que o valor mudou
	}
	var lineage *string
	if item.Op == "CONFIRM" {
		if err := tx.QueryRow(ctx, `SELECT confirm_item($1, $2, $3::trust_origin)::text`, j.ProjectID, item.TargetRef, origin).Scan(&lineage); err != nil {
			return err
		}
	} else {
		var module *string
		if item.Scope == "module" {
			module = &j.ModuleID
		}
		if err := tx.QueryRow(ctx, `SELECT (propose_item($1, $2, $3::uuid, $4::item_kind, $5, $6, $7, $8::trust_origin, $9, $10, $11,
			p_target_ref => $12, p_contradicts => $13, p_force_review => $14)).lineage_id::text`,
			j.ProjectID, item.TopicKey, module, item.Kind, item.Title, item.Body, item.Reason, origin, item.Confidence,
			item.Since(j.OccurredAt), item.SingleValue, item.TargetRef, item.Op == "CONTRADICTS", item.Doubtful).
			Scan(&lineage); err != nil {
			return err
		}
	}
	if lineage == nil {
		return nil
	}
	for _, ev := range item.Evidence {
		if _, err := tx.Exec(ctx, `SELECT add_evidence($1, $2, $3::trust_origin, $4)`, *lineage, j.EpisodeID, j.source(ev), ev.Quote); err != nil {
			return err
		}
	}
	// Só a palavra do usuário troca a referência antiga. O diff sozinho não prova que a mudança foi intencional.
	replace := item.Op == "CONFIRM" && origin == "user_prompt"
	for i, a := range item.Anchors {
		if _, err := tx.Exec(ctx, `SELECT add_anchor($1, $2, $3, $4, $5)`, *lineage, j.EpisodeID, a.Path, a.Snippet, replace && i == 0); err != nil {
			return err
		}
	}
	if item.Op != "CONFIRM" && !j.Unproven {
		if _, err := tx.Exec(ctx, `SELECT absorb_claims($1, $2)`, *lineage, j.EpisodeID); err != nil {
			return fmt.Errorf("retirar a cópia que o agente registrou: %w", err)
		}
	}
	if dictated {
		rows, err := tx.Query(ctx, wouldReplace, *lineage)
		if err != nil {
			return fmt.Errorf("ler o que a regra ditada encerraria: %w", err)
		}
		others, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct {
			Title   string
			Similar bool
		}])
		if err != nil {
			return fmt.Errorf("ler o que a regra ditada encerraria: %w", err)
		}
		for _, o := range others {
			// Outra regra com o mesmo assunto, ou a mesma regra com outro assunto: a pessoa decide.
			if o.Similar == item.SameSubject(o.Title) {
				return nil
			}
		}
		// A proposta recém-criada tem o id igual ao da linhagem. O banco ainda recusa contradição e turno atrasado.
		if _, err := tx.Exec(ctx, `SELECT accept_dictated($1, $2)`, *lineage, j.EpisodeID); err != nil {
			return fmt.Errorf("ativar regra ditada: %w", err)
		}
	}
	return nil
}

// repeats diz se o agente só registrou de novo uma regra que já vale ou já espera, com os mesmos números.
func (j *Job) repeats(ctx context.Context, tx pgx.Tx, item extractor.Item) (bool, error) {
	rows, err := tx.Query(ctx, `SELECT m.title, m.body FROM memory_items m JOIN topics t ON t.id = m.topic_id
		 WHERE m.project_id = $1 AND upper_inf(m.recorded_during) AND (m.ref = $3 OR t.key = $2)
		   AND ((m.status = 'active' AND m.valid_during @> now()) OR m.status = 'pending_approval')`, j.ProjectID, item.TopicKey, item.TargetRef)
	if err != nil {
		return false, fmt.Errorf("procurar regra repetida: %w", err)
	}
	facts, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct{ Title, Body string }])
	if err != nil {
		return false, fmt.Errorf("procurar regra repetida: %w", err)
	}
	for _, f := range facts {
		if item.Repeats(f.Title, f.Body, j.OccurredAt) {
			return true, nil
		}
	}
	return false, nil
}

// PostponeEpisode devolve o episódio à fila. Sem counted, a tentativa não pesa no limite: a culpa não é do episódio.
func (s *Store) PostponeEpisode(ctx context.Context, j *Job, wait time.Duration, counted bool, reason string) error {
	return s.closeAttempt(ctx, `UPDATE episodes SET next_attempt_at = now() + $2, extraction_note = $3,
		attempts = CASE WHEN $4 THEN attempts ELSE attempts - 1 END WHERE id = $1 AND state = 'queued'`,
		j.EpisodeID, wait, cleanNote(reason), counted)
}

func (s *Store) FailEpisode(ctx context.Context, j *Job, reason string) error {
	return s.closeAttempt(ctx, `UPDATE episodes SET state = 'failed', extraction_note = $2 WHERE id = $1 AND state = 'queued'`,
		j.EpisodeID, cleanNote(reason))
}

func (s *Store) closeAttempt(ctx context.Context, sql string, args ...any) error { // any: parâmetros do pgx
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	if _, err := s.pool.Exec(ctx, sql, args...); err != nil {
		return fmt.Errorf("atualizar episódio: %w", err)
	}
	return nil
}

func (s *Store) RecordCall(ctx context.Context, episode string, c llm.Completion, took time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	if _, err := s.pool.Exec(ctx, `INSERT INTO llm_calls (episode_id, purpose, model, provider, input_tokens, output_tokens, cost_usd, latency_ms)
		VALUES ($1, 'extract', $2, $3, $4, $5, $6::float8::numeric, $7)`,
		episode, c.Model, c.Provider, c.InputTokens, c.OutputTokens, c.CostUSD, took.Milliseconds()); err != nil {
		return fmt.Errorf("registrar custo: %w", err)
	}
	return nil
}

// SpentLastDay soma o custo das últimas 24 horas, em dólares.
func (s *Store) SpentLastDay(ctx context.Context) (float64, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	var spent float64
	if err := s.pool.QueryRow(ctx, `SELECT coalesce(sum(cost_usd), 0)::float8 FROM llm_calls WHERE at > now() - interval '24 hours'`).Scan(&spent); err != nil {
		return 0, fmt.Errorf("somar custo: %w", err)
	}
	return spent, nil
}

func (s *Store) ExpirePending(ctx context.Context, age time.Duration) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, extractionTx)
	defer cancel()
	var count int
	if err := s.pool.QueryRow(ctx, `SELECT expire_pending($1)`, age).Scan(&count); err != nil {
		return 0, fmt.Errorf("expirar pendências: %w", err)
	}
	return count, nil
}

func clipBytes(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	return strings.ToValidUTF8(text[:limit], "")
}

func cleanNote(text string) string {
	return clipBytes(strings.ToValidUTF8(withoutNUL(text), ""), maxNote)
}
