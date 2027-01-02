package store

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	reviewer       = "revisor" // o painel tem uma pessoa só, autenticada por senha e código
	maxPendingRows = 200
	maxActiveRows  = 500
	maxFailedRows  = 50
)

// ErrStale indica que o item já saiu do estado que a tela mostrava.
var ErrStale = errors.New("o item já foi decidido")

var uuidFormat = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

type Quote struct {
	Source string `json:"source"`
	Quote  string `json:"quote"`
	Agent  string `json:"agent"`
}

type Value struct {
	Ref       int       `json:"ref"`
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	ValidFrom time.Time `json:"valid_from"`
	Similar   bool      `json:"similar"` // só é trocado se a pessoa disser que o assunto é o mesmo
}

// Proposal é o que a pessoa decide: o valor novo, o que ele troca e as citações que o sustentam.
type Proposal struct {
	ID           string    `json:"id"`
	Ref          int       `json:"ref"`
	Project      string    `json:"project"`
	Module       *string   `json:"module"`
	Topic        string    `json:"topic"`
	Kind         string    `json:"kind"`
	Title        string    `json:"title"`
	Body         string    `json:"body"`
	Reason       *string   `json:"reason"`
	Origin       string    `json:"origin"`
	ValidFrom    time.Time `json:"valid_from"`
	ProposedAt   time.Time `json:"proposed_at"`
	Contradicts  bool      `json:"contradicts"`
	SimilarTopic *string   `json:"similar_topic"`
	Replaces     []Value   `json:"replaces"`
	Quotes       []Quote   `json:"quotes"`
}

// Proposals agrupa por assunto, na ordem em que chegaram.
func (s *Store) Proposals(ctx context.Context) ([]Proposal, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	rows, err := s.pool.Query(ctx, `
		SELECT n.id::text, n.ref, p.slug, pm.name, t.key, n.kind::text, n.title, n.body, n.reason, n.origin::text,
		       lower(n.valid_during), n.proposed_at,
		       EXISTS (SELECT 1 FROM memory_edges e WHERE e.src = n.lineage_id AND e.kind = 'CONTRADICTS'), st.key,
		       coalesce((SELECT jsonb_agg(jsonb_build_object('ref', m.ref, 'title', m.title, 'body', m.body,
		                                  'valid_from', lower(m.valid_during), 'similar', m.topic_id <> n.topic_id AND m.lineage_id IS DISTINCT FROM n.supersedes) ORDER BY lower(m.valid_during) DESC)
		                   FROM memory_items m
		                  WHERE m.project_id = n.project_id AND m.status = 'active' AND upper_inf(m.recorded_during) AND m.valid_during @> now()
		                    AND (m.lineage_id = n.supersedes
		                         OR (m.scope_key = n.scope_key AND ((n.single_value AND m.topic_id = n.topic_id) OR m.topic_id = n.similar_topic)))), '[]'),
		       coalesce((SELECT jsonb_agg(jsonb_build_object('source', v.source, 'quote', v.quote, 'agent', e.agent) ORDER BY e.occurred_at, v.quote)
		                   FROM item_evidence v JOIN episodes e ON e.id = v.episode_id WHERE v.lineage_id = n.lineage_id), '[]')
		  FROM memory_items n JOIN projects p ON p.id = n.project_id JOIN topics t ON t.id = n.topic_id
		  LEFT JOIN project_modules pm ON pm.id = n.module_id LEFT JOIN topics st ON st.id = n.similar_topic
		 WHERE n.status = 'pending_approval'
		 ORDER BY p.slug, min(n.proposed_at) OVER (PARTITION BY n.topic_id), t.key, n.proposed_at LIMIT $1`, maxPendingRows)
	if err != nil {
		return nil, fmt.Errorf("ler propostas: %w", err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Proposal])
	if err != nil {
		return nil, fmt.Errorf("ler propostas: %w", err)
	}
	return found, nil
}

type ActiveItem struct {
	ID          string     `json:"id"`
	Ref         int        `json:"ref"`
	Project     string     `json:"project"`
	Module      *string    `json:"module"`
	Topic       string     `json:"topic"`
	Kind        string     `json:"kind"`
	Title       string     `json:"title"`
	Body        string     `json:"body"`
	Approved    bool       `json:"approved"`
	NeedsReview bool       `json:"needs_review"`
	ValidFrom   time.Time  `json:"valid_from"`
	Drift       []Drift    `json:"drift"`
	Recent      bool       `json:"recent"`    // ditada no pedido, entrou sem revisão nos últimos 7 dias
	Said        *string    `json:"said"`      // o que o usuário escreveu
	Previous    *string    `json:"previous"`  // o valor que volta se a pessoa desfizer
	Scheduled   bool       `json:"scheduled"` // ainda não começou a valer
	Until       *time.Time `json:"until"`
	FromCode    bool       `json:"from_code"` // a pessoa mandou mudar e o número veio do código
}

// Drift é um trecho de código que não bate mais com a regra. Now é nil quando ele sumiu.
type Drift struct {
	Path string  `json:"path"`
	Was  string  `json:"was"`
	Now  *string `json:"now"`
}

const recentDictated = `(m.approved_by = 'ditado' AND m.approved_at > now() - interval '7 days')`

func (s *Store) ActiveItems(ctx context.Context) ([]ActiveItem, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	rows, err := s.pool.Query(ctx, `
		SELECT m.id::text, m.ref, p.slug, pm.name, t.key, m.kind::text, m.title, m.body, m.approved_by IS NOT NULL, m.needs_review,
		       lower(m.valid_during),
		       coalesce((SELECT jsonb_agg(jsonb_build_object('path', c.rel_path, 'was', c.snippet, 'now', c.candidate) ORDER BY c.rel_path, c.id)
		                   FROM code_anchors c WHERE c.lineage_id = m.lineage_id AND c.state IN ('changed', 'missing')), '[]'),
		       coalesce(`+recentDictated+`, false),
		       (SELECT v.quote FROM item_evidence v JOIN episodes e ON e.id = v.episode_id
		         WHERE v.lineage_id = m.lineage_id AND v.source = 'user_prompt' ORDER BY e.occurred_at DESC, v.quote LIMIT 1),
		       (SELECT o.title FROM memory_items o JOIN memory_edges e ON e.dst = o.lineage_id AND e.src = m.lineage_id AND e.kind = 'SUPERSEDES'
		         WHERE o.status = 'active' AND upper_inf(o.recorded_during) AND upper(o.valid_during) = lower(m.valid_during) ORDER BY o.ref LIMIT 1),
		       lower(m.valid_during) > now(), upper(m.valid_during), m.origin = 'code_diff'
		  FROM memory_items m JOIN projects p ON p.id = m.project_id JOIN topics t ON t.id = m.topic_id
		  LEFT JOIN project_modules pm ON pm.id = m.module_id
		 WHERE m.status = 'active' AND upper_inf(m.recorded_during) AND NOT isempty(m.valid_during)
		   AND (upper_inf(m.valid_during) OR upper(m.valid_during) > now())
		 ORDER BY EXISTS (SELECT 1 FROM code_anchors c WHERE c.lineage_id = m.lineage_id AND c.state IN ('changed', 'missing')) DESC,
		          coalesce(`+recentDictated+`, false) DESC, p.slug, m.kind, m.ref LIMIT $1`, maxActiveRows)
	if err != nil {
		return nil, fmt.Errorf("ler memória: %w", err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[ActiveItem])
	if err != nil {
		return nil, fmt.Errorf("ler memória: %w", err)
	}
	return found, nil
}

type FailedEpisode struct {
	ID         string    `json:"id"`
	Project    string    `json:"project"`
	Agent      string    `json:"agent"`
	OccurredAt time.Time `json:"occurred_at"`
	Reason     string    `json:"reason"`
}

type QueueStatus struct {
	Queued   int             `json:"queued"`
	Waiting  *string         `json:"waiting"` // motivo do episódio que está em espera há mais tempo
	SpentDay float64         `json:"spent_day"`
	Failed   []FailedEpisode `json:"failed"`
}

func (s *Store) QueueStatus(ctx context.Context) (QueueStatus, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	var q QueueStatus
	if err := s.pool.QueryRow(ctx, `SELECT count(*), (SELECT extraction_note FROM episodes
		 WHERE state = 'queued' AND extraction_note IS NOT NULL AND next_attempt_at > now() ORDER BY occurred_at LIMIT 1)
		FROM episodes WHERE state = 'queued'`).Scan(&q.Queued, &q.Waiting); err != nil {
		return QueueStatus{}, fmt.Errorf("ler fila: %w", err)
	}
	var err error
	if q.SpentDay, err = s.SpentLastDay(ctx); err != nil {
		return QueueStatus{}, err
	}
	rows, err := s.pool.Query(ctx, `SELECT e.id::text, p.slug, e.agent::text, e.occurred_at, coalesce(e.extraction_note, '')
		FROM episodes e JOIN projects p ON p.id = e.project_id WHERE e.state = 'failed' ORDER BY e.occurred_at DESC LIMIT $1`, maxFailedRows)
	if err != nil {
		return QueueStatus{}, fmt.Errorf("ler falhas: %w", err)
	}
	if q.Failed, err = pgx.CollectRows(rows, pgx.RowToStructByPos[FailedEpisode]); err != nil {
		return QueueStatus{}, fmt.Errorf("ler falhas: %w", err)
	}
	return q, nil
}

// Approve ativa a proposta. from zero mantém a data proposta.
func (s *Store) Approve(ctx context.Context, item string, from time.Time, sameTopic bool) error {
	var at *time.Time
	if !from.IsZero() {
		at = &from
	}
	return s.decide(ctx, item, `SELECT approve_item($1, $2, $3, $4)`, reviewer, at, sameTopic)
}

func (s *Store) Reject(ctx context.Context, item string) error {
	return s.decide(ctx, item, `SELECT close_pending($1, $2, 'reject')`, reviewer)
}

func (s *Store) Retract(ctx context.Context, item string) error {
	return s.decide(ctx, item, `SELECT retract_item($1, $2)`, reviewer)
}

// Undo tira uma regra ditada e reabre o valor que ela tinha encerrado.
func (s *Store) Undo(ctx context.Context, item string) error {
	return s.decide(ctx, item, `SELECT undo_dictated($1, $2)`, reviewer)
}

func (s *Store) decide(ctx context.Context, item, sql string, args ...any) error { // any: parâmetros do pgx
	if !uuidFormat.MatchString(item) {
		return ErrNotFound
	}
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	_, err := s.pool.Exec(ctx, sql, append([]any{item}, args...)...)
	var db *pgconn.PgError
	if errors.As(err, &db) && (db.Code == "55000" || db.Code == "P0002") {
		return ErrStale
	}
	if err != nil {
		return fmt.Errorf("gravar decisão: %w", err)
	}
	return nil
}

// RetryEpisode devolve um episódio que falhou para a fila.
func (s *Store) RetryEpisode(ctx context.Context, episode string) error {
	if !uuidFormat.MatchString(episode) {
		return ErrNotFound
	}
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	tag, err := s.pool.Exec(ctx, `UPDATE episodes SET state = 'queued', attempts = 0, next_attempt_at = now(), extraction_note = NULL
		WHERE id = $1 AND state = 'failed'`, episode)
	if err != nil {
		return fmt.Errorf("devolver episódio à fila: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrStale
	}
	s.notifyQueued()
	return nil
}
