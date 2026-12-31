package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	proposedBudget = 200 // tokens, separado dos fatos vigentes
	maxProposed    = 25
	waitingBudget  = 400
	maxWaiting     = 5
	maxScanned     = 500 // turnos parados em que a busca procura, dos mais novos
)

// Proposed é um valor que espera aprovação. O agente vê o valor com a origem, e nunca como fato vigente.
type Proposed struct {
	Ref      int       `json:"ref"`
	Title    string    `json:"title"`
	Origin   string    `json:"origin"`
	Since    time.Time `json:"since"`
	Replaces *int      `json:"replaces"` // ref do valor vigente que ele trocaria
}

// WaitingTurn é um pedido que a extração ainda não leu.
type WaitingTurn struct {
	OccurredAt time.Time `json:"occurred_at"`
	Agent      string    `json:"agent"`
	Request    string    `json:"request"`
}

// proposed traz a proposta mais nova de cada assunto. Fica de fora a que não tem prova no pedido nem no código, que pode ser
// invenção do modelo ou texto colado, e a que é mais velha que o valor vigente.
const proposed = `
	SELECT DISTINCT ON (subject) * FROM (
	  SELECT w.ref, w.title, w.origin::text AS origin, lower(w.valid_during) AS since, o.ref AS replaces, w.module_id, w.topic_id, w.search_doc,
	         coalesce(o.lineage_id::text, CASE WHEN w.single_value THEN w.topic_id::text || w.scope_key::text ELSE w.id::text END) AS subject
	    FROM memory_items w
	    LEFT JOIN LATERAL (
	      SELECT m.ref, m.lineage_id, lower(m.valid_during) AS since FROM memory_items m
	       WHERE m.project_id = w.project_id AND ` + current + `
	         AND (m.lineage_id = w.supersedes OR (w.single_value AND m.scope_key = w.scope_key AND m.topic_id = w.topic_id))
	       ORDER BY m.lineage_id IS NOT DISTINCT FROM w.supersedes DESC, m.ref LIMIT 1) o ON true
	   WHERE w.project_id = $1 AND w.status = 'pending_approval' AND w.origin <> 'assistant_claim'
	     AND (o.since IS NULL OR o.since <= lower(w.valid_during))
	) p ORDER BY subject, since DESC, ref DESC`

func (s *Store) proposals(ctx context.Context, filter, order string, args ...any) ([]Proposed, error) { // any: parâmetros do pgx
	rows, err := s.pool.Query(ctx, `SELECT q.ref, q.title, q.origin, q.since, q.replaces FROM (`+proposed+`) q
		WHERE `+filter+` ORDER BY `+order+fmt.Sprintf(" LIMIT %d", maxProposed), args...)
	if err != nil {
		return nil, fmt.Errorf("ler valores à espera de aprovação: %w", err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Proposed])
	if err != nil {
		return nil, fmt.Errorf("ler valores à espera de aprovação: %w", err)
	}
	kept, _ := cut(found, proposedBudget, func(p Proposed) int { return tokens(p.Title) + 8 })
	return kept, nil
}

// indexProposals põe primeiro o que trocaria um valor vigente: é onde o agente erraria sem o aviso.
func (s *Store) indexProposals(ctx context.Context, key indexKey) ([]Proposed, error) {
	return s.proposals(ctx, `(q.module_id IS NULL OR q.module_id = $2)`, `(q.replaces IS NULL), q.since DESC, q.ref`, key.project, key.module)
}

const searchTerms = `(nullif(replace(plainto_tsquery('portuguese', f_unaccent($2))::text, '&', '|'), '')::tsquery
	|| nullif(replace(plainto_tsquery('simple', f_unaccent(f_split_ident($2)))::text, '&', '|'), '')::tsquery)`

// SearchProposals acha pelo texto e pelos fatos que a mesma busca trouxe.
func (s *Store) SearchProposals(ctx context.Context, sess Session, query string, found []Entry) ([]Proposed, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	refs := make([]int, len(found))
	for i, e := range found {
		refs[i] = e.Ref
	}
	return s.proposals(ctx, `q.replaces = ANY ($3) OR q.search_doc @@ `+searchTerms,
		`ts_rank(q.search_doc, `+searchTerms+`, 1) DESC NULLS LAST, q.since DESC, q.ref`, sess.ProjectID, withoutNUL(query), refs)
}

func (s *Store) TopicProposals(ctx context.Context, sess Session, topic string) ([]Proposed, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	return s.proposals(ctx, `EXISTS (SELECT 1 FROM topics t WHERE t.project_id = $1 AND t.key = $2
		AND (q.topic_id = coalesce(t.merged_into, t.id)
		     OR EXISTS (SELECT 1 FROM memory_items m WHERE m.project_id = $1 AND m.ref = q.replaces AND m.topic_id = coalesce(t.merged_into, t.id))))`,
		`q.since DESC, q.ref`, sess.ProjectID, withoutNUL(topic))
}

func (s *Store) RefProposals(ctx context.Context, sess Session, refs []int) ([]Proposed, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	return s.proposals(ctx, `q.replaces = ANY ($2) OR q.ref = ANY ($2)`, `q.since DESC, q.ref`, sess.ProjectID, refs)
}

// Pedido colado e decisão enviada pelo modelo não contam: não são a palavra do usuário.
const waiting = `project_id = $1 AND state IN ('queued', 'failed') AND NOT intent_pasted AND idempotency_key NOT LIKE '` + modelKeyPrefix + `%' AND user_intent <> ''`

// WaitingTurns conta os pedidos que a extração ainda não leu.
func (s *Store) WaitingTurns(ctx context.Context, sess Session) (n int, err error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM episodes WHERE `+waiting, sess.ProjectID).Scan(&n); err != nil {
		return 0, fmt.Errorf("contar turnos à espera: %w", err)
	}
	return n, nil
}

// SearchWaiting procura nos pedidos ainda não lidos e devolve o trecho literal em volta das palavras achadas.
func (s *Store) SearchWaiting(ctx context.Context, sess Session, query string) ([]WaitingTurn, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	rows, err := s.pool.Query(ctx, `
		SELECT e.occurred_at, e.agent::text,
		       CASE WHEN char_length(e.said) <= 300 THEN e.said
		            ELSE ts_headline('portuguese', e.said, `+searchTerms+`, 'StartSel="",StopSel="",MaxWords=50,MinWords=25,MaxFragments=1') END
		  FROM (SELECT occurred_at, id, agent, left(user_intent, 4000) AS said FROM episodes
		         WHERE `+waiting+` ORDER BY occurred_at DESC LIMIT $3) e,
		       LATERAL (SELECT to_tsvector('portuguese', f_unaccent(e.said)) || to_tsvector('simple', f_unaccent(f_split_ident(e.said))) AS doc) d
		 WHERE d.doc @@ `+searchTerms+`
		 ORDER BY ts_rank(d.doc, `+searchTerms+`, 1) DESC, e.occurred_at DESC, e.id LIMIT $4`, sess.ProjectID, withoutNUL(query), maxScanned, maxWaiting)
	if err != nil {
		return nil, fmt.Errorf("buscar nos turnos à espera: %w", err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[WaitingTurn])
	if err != nil {
		return nil, fmt.Errorf("buscar nos turnos à espera: %w", err)
	}
	kept, _ := cut(found, waitingBudget, func(w WaitingTurn) int { return tokens(w.Request) })
	return kept, nil
}
