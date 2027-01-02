package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	maxConnectionRows = 300
	maxProjectRows    = 300
	maxPastRows       = 500
	maxRecentTurns    = 12
)

// Connection é um código: um computador e um agente.
type Connection struct {
	ID        string     `json:"id"`
	Machine   string     `json:"machine"`
	Agent     string     `json:"agent"`
	State     string     `json:"state"` // ativo, vencido ou revogado
	CreatedAt time.Time  `json:"created_at"`
	ExpiresAt time.Time  `json:"expires_at"`
	LastUsed  *time.Time `json:"last_used"`
	Viewable  bool       `json:"viewable"` // o painel consegue mostrar o código de novo
	Projects  []string   `json:"projects"`
	Turns     int        `json:"turns"`
}

// Connections traz as ativas primeiro e, em cada grupo, a usada há menos tempo.
func (s *Store) Connections(ctx context.Context) ([]Connection, error) {
	return collect[Connection](ctx, s, "ler conexões", `
		SELECT t.id::text, m.label, t.agent::text,
		       CASE WHEN t.revoked_at IS NOT NULL OR m.revoked_at IS NOT NULL THEN 'revogado'
		            WHEN t.expires_at <= now() THEN 'vencido' ELSE 'ativo' END,
		       t.created_at, t.expires_at, t.last_used_at, t.token_sealed IS NOT NULL,
		       coalesce((SELECT array_agg(DISTINCT p.display_name) FROM agent_sessions a JOIN projects p ON p.id = a.project_id
		                  WHERE a.token_id = t.id AND p.archived_at IS NULL), '{}'),
		       (SELECT count(*) FROM episodes e JOIN agent_sessions a ON a.ctx = e.ctx WHERE a.token_id = t.id)
		  FROM api_tokens t JOIN machines m ON m.id = t.machine_id
		 WHERE t.scope = 'agent'
		 ORDER BY (t.revoked_at IS NULL AND m.revoked_at IS NULL AND t.expires_at > now()) DESC,
		          t.last_used_at DESC NULLS LAST, t.created_at DESC LIMIT $1`, maxConnectionRows)
}

// SealedToken devolve o código cifrado e o SHA-256 dele, que entra na conferência ao abrir.
func (s *Store) SealedToken(ctx context.Context, id string) (sealed, sum []byte, err error) {
	if !uuidFormat.MatchString(id) {
		return nil, nil, ErrNotFound
	}
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	err = s.pool.QueryRow(ctx, `SELECT token_sealed, token_sha256 FROM api_tokens
		WHERE id = $1 AND revoked_at IS NULL AND token_sealed IS NOT NULL`, id).Scan(&sealed, &sum)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, ErrNotFound
	}
	if err != nil {
		return nil, nil, fmt.Errorf("ler código: %w", err)
	}
	return sealed, sum, nil
}

// RenewToken troca o código de uma conexão que não foi encerrada. O anterior para de funcionar na hora.
func (s *Store) RenewToken(ctx context.Context, id string, seal Sealer) (NewToken, error) {
	if !uuidFormat.MatchString(id) {
		return NewToken{}, ErrNotFound
	}
	find, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	var machine, agent string
	err := s.pool.QueryRow(find, `SELECT m.label, t.agent::text FROM api_tokens t JOIN machines m ON m.id = t.machine_id
		WHERE t.id = $1 AND t.revoked_at IS NULL AND m.revoked_at IS NULL`, id).Scan(&machine, &agent)
	if errors.Is(err, pgx.ErrNoRows) {
		return NewToken{}, ErrNotFound
	}
	if err != nil {
		return NewToken{}, fmt.Errorf("procurar conexão: %w", err)
	}
	return s.IssueToken(ctx, machine, agent, true, seal)
}

type Folder struct {
	Machine string `json:"machine"`
	Path    string `json:"path"`
	Module  string `json:"module"`
}

type ProjectSummary struct {
	ID        string     `json:"id"`
	Slug      string     `json:"slug"`
	Name      string     `json:"name"`
	CreatedAt time.Time  `json:"created_at"`
	Folders   []Folder   `json:"folders"`
	Memories  int        `json:"memories"`
	Pending   int        `json:"pending"`
	Turns     int        `json:"turns"`
	LastTurn  *time.Time `json:"last_turn"`
	Agents    []string   `json:"agents"`
}

const currentItem = `m.status = 'active' AND upper_inf(m.recorded_during) AND m.valid_during @> now()`

func (s *Store) Projects(ctx context.Context) ([]ProjectSummary, error) {
	return collect[ProjectSummary](ctx, s, "ler projetos", `
		SELECT p.id::text, p.slug, p.display_name, p.created_at,
		       coalesce((SELECT jsonb_agg(jsonb_build_object('machine', mc.label, 'path', mp.abs_path, 'module', pm.name) ORDER BY mc.label, mp.abs_path)
		                   FROM module_paths mp JOIN project_modules pm ON pm.id = mp.module_id JOIN machines mc ON mc.id = mp.machine_id
		                  WHERE pm.project_id = p.id), '[]'),
		       (SELECT count(*) FROM memory_items m WHERE m.project_id = p.id AND `+currentItem+`),
		       (SELECT count(*) FROM memory_items m WHERE m.project_id = p.id AND m.status = 'pending_approval'),
		       (SELECT count(*) FROM episodes e WHERE e.project_id = p.id),
		       (SELECT max(e.occurred_at) FROM episodes e WHERE e.project_id = p.id),
		       coalesce((SELECT array_agg(DISTINCT e.agent::text) FROM episodes e WHERE e.project_id = p.id AND e.agent <> 'human'), '{}')
		  FROM projects p WHERE p.archived_at IS NULL
		 ORDER BY (SELECT max(e.occurred_at) FROM episodes e WHERE e.project_id = p.id) DESC NULLS LAST, p.slug LIMIT $1`, maxProjectRows)
}

// PastItem é um valor que já valeu e foi trocado.
type PastItem struct {
	ID        string    `json:"id"`
	Ref       int       `json:"ref"`
	Project   string    `json:"project"`
	Module    *string   `json:"module"`
	Topic     string    `json:"topic"`
	Kind      string    `json:"kind"`
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	ValidFrom time.Time `json:"valid_from"`
	Until     time.Time `json:"until"`
}

func (s *Store) PastItems(ctx context.Context) ([]PastItem, error) {
	return collect[PastItem](ctx, s, "ler valores anteriores", `
		SELECT m.id::text, m.ref, p.slug, pm.name, t.key, m.kind::text, m.title, m.body, lower(m.valid_during), upper(m.valid_during)
		  FROM memory_items m JOIN projects p ON p.id = m.project_id JOIN topics t ON t.id = m.topic_id
		  LEFT JOIN project_modules pm ON pm.id = m.module_id
		 WHERE m.status = 'active' AND upper_inf(m.recorded_during) AND upper(m.valid_during) <= now()
		 ORDER BY upper(m.valid_during) DESC, m.ref LIMIT $1`, maxPastRows)
}

type Totals struct {
	Memories      int   `json:"memories"`
	Pending       int   `json:"pending"`
	Projects      int   `json:"projects"`
	Turns         int   `json:"turns"`
	TurnsWeek     int   `json:"turns_week"`
	DatabaseBytes int64 `json:"database_bytes"`
}

func (s *Store) Totals(ctx context.Context) (Totals, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	var t Totals
	if err := s.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM memory_items m WHERE `+currentItem+`),
		(SELECT count(*) FROM memory_items WHERE status = 'pending_approval'),
		(SELECT count(*) FROM projects WHERE archived_at IS NULL), (SELECT count(*) FROM episodes),
		(SELECT count(*) FROM episodes WHERE occurred_at > now() - interval '7 days'), pg_database_size(current_database())`).
		Scan(&t.Memories, &t.Pending, &t.Projects, &t.Turns, &t.TurnsWeek, &t.DatabaseBytes); err != nil {
		return Totals{}, fmt.Errorf("somar totais: %w", err)
	}
	return t, nil
}

// Turn é um pedido recente, só com o começo do texto.
type Turn struct {
	ID         string    `json:"id"`
	Project    string    `json:"project"`
	Agent      string    `json:"agent"`
	Machine    *string   `json:"machine"`
	OccurredAt time.Time `json:"occurred_at"`
	Said       string    `json:"said"`
	State      string    `json:"state"`
	Learned    int       `json:"learned"` // memórias que citam este pedido
}

func (s *Store) RecentTurns(ctx context.Context) ([]Turn, error) {
	return collect[Turn](ctx, s, "ler atividade", `
		SELECT e.id::text, p.slug, e.agent::text, mc.label, e.occurred_at, left(e.user_intent, 200), e.state::text,
		       (SELECT count(DISTINCT v.lineage_id) FROM item_evidence v WHERE v.episode_id = e.id)
		  FROM episodes e JOIN projects p ON p.id = e.project_id
		  LEFT JOIN agent_sessions a ON a.ctx = e.ctx LEFT JOIN api_tokens t ON t.id = a.token_id LEFT JOIN machines mc ON mc.id = t.machine_id
		 WHERE e.purged_at IS NULL
		 ORDER BY e.occurred_at DESC LIMIT $1`, maxRecentTurns)
}

func collect[T any](ctx context.Context, s *Store, doing, sql string, args ...any) ([]T, error) { // any: linha e parâmetros do pgx
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", doing, err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[T])
	if err != nil {
		return nil, fmt.Errorf("%s: %w", doing, err)
	}
	return found, nil
}
