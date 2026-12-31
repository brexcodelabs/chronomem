package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/brexcodelabs/chronomem/internal/scrub"
)

// Orçamentos em tokens estimados (4 caracteres por token). O corte é sempre em item inteiro.
const (
	indexBudget    = 1000
	rulesBudget    = 700
	alertsBudget   = 200 // reservado: regra demais não pode esconder que uma delas está em revisão
	searchBudget   = 400
	timelineBudget = 600
	getBudget      = 2000
	evidenceBudget = 800

	indexTTL     = time.Minute // um fato pode começar ou terminar de valer sem gravação nova
	maxCached    = 1000
	maxIndexRows = 300
)

const clockSkew = 5 * time.Minute // o relógio da máquina do agente pode estar adiantado

// ValidityMoved diz se alguma regra começou ou deixou de valer, só pela passagem do tempo, depois de o cliente copiar o índice.
func (s *Store) ValidityMoved(ctx context.Context, sess Session, copied *time.Time) (bool, error) {
	if copied == nil {
		return true, nil // cliente antigo não diz a idade da cópia
	}
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	var moved bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM memory_items m
		 WHERE m.project_id = $1 AND m.status = 'active' AND upper_inf(m.recorded_during)
		   AND tstzrange(least($2, now()), now(), '(]') && m.valid_during
		   AND (lower(m.valid_during) > $2 OR upper(m.valid_during) <= now()))`,
		sess.ProjectID, copied.Add(-clockSkew)).Scan(&moved)
	if err != nil {
		return false, fmt.Errorf("conferir validade do índice: %w", err)
	}
	return moved, nil
}

// Item vigente: aprovado ou observado, registro aberto e dentro da validade.
const current = `m.status = 'active' AND upper_inf(m.recorded_during) AND m.valid_during @> now()`

const trust = `CASE WHEN m.approved_by IS NULL THEN 'observed' ELSE 'approved' END`

// pendingChange: existe proposta esperando aprovação que trocaria este item. Assunto só parecido não conta: na comparação de
// 30/12/2026, as 50 sugestões de assunto parecido eram de outra coisa (margem do teclado e do tablet), e as 48 trocas propostas tinham alvo.
const pendingChange = `EXISTS (SELECT 1 FROM memory_items w WHERE w.project_id = m.project_id AND w.status = 'pending_approval'
	AND (w.supersedes = m.lineage_id OR (w.single_value AND w.scope_key = m.scope_key AND w.topic_id = m.topic_id)))`

type Rule struct {
	Ref           int    `json:"ref"`
	Text          string `json:"text"`
	PendingChange bool   `json:"pending_change"`
	NeedsReview   bool   `json:"needs_review"`
}

type Entry struct {
	Ref           int    `json:"ref"`
	Title         string `json:"title"`
	Kind          string `json:"kind"`
	Trust         string `json:"trust"`
	NeedsReview   bool   `json:"needs_review"`
	PendingChange bool   `json:"pending_change"`
	TokenCost     int    `json:"token_cost"`
}

type Alert struct {
	Type  string `json:"type"`
	Topic string `json:"topic"`
	Ref   int    `json:"ref,omitempty"`
}

type Index struct {
	Rules   []Rule
	Items   []Entry
	Alerts  []Alert
	Omitted int
	// Proposals traz os valores que esperam aprovação, fora do orçamento dos fatos vigentes.
	Proposals []Proposed
}

type indexKey struct{ project, module string }

type cachedIndex struct {
	epoch int64
	at    time.Time
	index Index
}

// Index devolve a Layer 1 da memória do processo. O epoch vem da conferência do ctx, feita a cada chamada;
// por isso uma gravação de fora do servidor também invalida a cópia.
func (s *Store) Index(ctx context.Context, sess Session) (Index, error) {
	key := indexKey{sess.ProjectID, sess.ModuleID}
	s.mu.Lock()
	hit, ok := s.index[key]
	s.mu.Unlock()
	if ok && hit.epoch == sess.Epoch && time.Since(hit.at) < indexTTL {
		return hit.index, nil
	}
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	built, err := s.buildIndex(ctx, key)
	if err != nil {
		return Index{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.index) >= maxCached {
		clear(s.index)
	}
	s.index[key] = cachedIndex{sess.Epoch, time.Now(), built}
	return built, nil
}

type indexRow struct {
	Entry
	Body string
}

func (s *Store) buildIndex(ctx context.Context, key indexKey) (Index, error) {
	var total int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM memory_items m WHERE m.project_id = $1 AND `+current, key.project).Scan(&total); err != nil {
		return Index{}, fmt.Errorf("contar itens: %w", err)
	}
	// Prioridade do blueprint: regras, arquitetura do módulo atual, lições, features.
	rows, err := s.pool.Query(ctx, `
		SELECT m.ref, m.title, m.kind::text, `+trust+`, m.needs_review, `+pendingChange+`, m.token_cost, m.body
		  FROM memory_items m
		 WHERE m.project_id = $1 AND (m.module_id IS NULL OR m.module_id = $2) AND `+current+`
		 ORDER BY CASE WHEN m.kind = 'BUSINESS_RULE' THEN 0
		               WHEN m.kind = 'ARCHITECTURE' THEN CASE WHEN m.module_id = $2 THEN 1 ELSE 2 END
		               WHEN m.kind = 'BUGFIX_LESSON' THEN 3 ELSE 4 END,
		          CASE WHEN m.kind = 'BUSINESS_RULE' THEN m.ref END, lower(m.valid_during) DESC, m.ref
		 LIMIT $3`, key.project, key.module, maxIndexRows)
	if err != nil {
		return Index{}, fmt.Errorf("ler índice: %w", err)
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (indexRow, error) {
		var r indexRow
		err := row.Scan(&r.Ref, &r.Title, &r.Kind, &r.Trust, &r.NeedsReview, &r.PendingChange, &r.TokenCost, &r.Body)
		return r, err
	})
	if err != nil {
		return Index{}, fmt.Errorf("ler índice: %w", err)
	}
	// Uma linha por alerta e assunto: a mudança pendente só alerta quando já existe um valor vigente no mesmo escopo.
	rows, err = s.pool.Query(ctx, `
		SELECT DISTINCT ON (a.type, t.key) a.type, t.key, a.ref FROM (
		  SELECT 'pending_change' AS type, m.topic_id, m.ref FROM memory_items m
		   WHERE m.project_id = $1 AND (m.module_id IS NULL OR m.module_id = $2) AND `+current+` AND `+pendingChange+`
		  UNION ALL
		  SELECT 'drift', m.topic_id, m.ref FROM memory_items m
		    JOIN code_anchors c ON c.lineage_id = m.lineage_id AND c.state IN ('changed', 'missing')
		   WHERE m.project_id = $1 AND (m.module_id IS NULL OR m.module_id = $2) AND `+current+`
		  UNION ALL
		  SELECT 'contradiction', m.topic_id, m.ref FROM memory_items m
		    JOIN memory_edges e ON e.src = m.lineage_id AND e.kind = 'CONTRADICTS'
		    JOIN memory_items o ON o.lineage_id = e.dst AND o.status = 'active' AND upper_inf(o.recorded_during) AND o.valid_during @> now()
		   WHERE m.project_id = $1 AND (m.module_id IS NULL OR m.module_id = $2) AND `+current+`
		) a JOIN topics t ON t.id = a.topic_id ORDER BY a.type, t.key, a.ref`, key.project, key.module)
	if err != nil {
		return Index{}, fmt.Errorf("ler alertas: %w", err)
	}
	alerts, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Alert])
	if err != nil {
		return Index{}, fmt.Errorf("ler alertas: %w", err)
	}
	out := packIndex(found, alerts, total)
	out.Proposals, err = s.indexProposals(ctx, key)
	return out, err
}

func packIndex(found []indexRow, alerts []Alert, total int) Index {
	out := Index{Rules: []Rule{}, Items: []Entry{}, Alerts: []Alert{}}
	split := slices.IndexFunc(found, func(r indexRow) bool { return r.Kind != "BUSINESS_RULE" })
	if split < 0 {
		split = len(found)
	}
	full := 0
	for _, r := range found[:split] {
		full += tokens(r.Body)
	}
	// Sem espaço para todos, a mudança pendente vem antes do drift: com ela, nem o valor antigo nem o novo é certo.
	order := []string{"pending_change", "contradiction", "drift"}
	slices.SortStableFunc(alerts, func(a, b Alert) int { return slices.Index(order, a.Type) - slices.Index(order, b.Type) })
	alerts, _ = cut(alerts, alertsBudget, func(a Alert) int { return tokens(a.Topic) })
	reserved := 0
	for _, a := range alerts {
		reserved += tokens(a.Topic)
	}
	used := reserved
	fits := func(cost int) bool {
		if used+cost > indexBudget {
			return false
		}
		used += cost
		return true
	}
	for _, r := range found[:split] {
		text := r.Body
		if full > rulesBudget {
			text = r.Title
		}
		if !fits(tokens(text)) {
			break
		}
		out.Rules = append(out.Rules, Rule{r.Ref, text, r.PendingChange, r.NeedsReview})
	}
	out.Alerts = append(out.Alerts, alerts...)
	for _, r := range found[split:] {
		if !fits(tokens(r.Title)) {
			break
		}
		out.Items = append(out.Items, r.Entry)
	}
	out.Omitted = total - len(out.Rules) - len(out.Items)
	return out
}

// tokens usa a mesma estimativa da coluna token_cost: 4 caracteres por token mais a moldura do item.
func tokens(texts ...string) int {
	n := 0
	for _, t := range texts {
		n += len([]rune(t))
	}
	return n/4 + 8
}

// cut mantém os primeiros itens que cabem no orçamento e devolve quantos ficaram de fora.
func cut[T any](items []T, budget int, cost func(T) int) ([]T, int) {
	used := 0
	for i, item := range items {
		if used += cost(item); used > budget && i > 0 {
			return items[:i], len(items) - i
		}
	}
	return items, 0
}

func (s *Store) Search(ctx context.Context, sess Session, query string, limit int) ([]Entry, int, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	rows, err := s.pool.Query(ctx, `
		SELECT f.ref, f.title, f.kind::text, `+trust+`, f.needs_review, `+pendingChange+`, f.token_cost
		  FROM mem_search($1, $2, p_module => $3, p_limit => $4) WITH ORDINALITY
		       AS f(ref, title, kind, origin, needs_review, token_cost, valid_from, score, found_by, n)
		  JOIN memory_items m ON m.project_id = $1 AND m.ref = f.ref AND m.status = 'active'
		       AND upper_inf(m.recorded_during) AND lower(m.valid_during) = f.valid_from
		 ORDER BY f.n`, sess.ProjectID, withoutNUL(query), sess.ModuleID, limit)
	if err != nil {
		return nil, 0, fmt.Errorf("buscar: %w", err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Entry])
	if err != nil {
		return nil, 0, fmt.Errorf("buscar: %w", err)
	}
	kept, omitted := cut(found, searchBudget, func(e Entry) int { return tokens(e.Title) })
	return kept, omitted, nil
}

type TimelineEntry struct {
	Ref          int        `json:"ref"`
	Title        string     `json:"title"`
	ValidFrom    time.Time  `json:"valid_from"`
	ValidUntil   *time.Time `json:"valid_until"`
	SupersededBy *int       `json:"superseded_by"`
	Reason       *string    `json:"reason"`
}

// TopicOf devolve o assunto de uma ref do projeto.
func (s *Store) TopicOf(ctx context.Context, sess Session, ref int) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	var key string
	err := s.pool.QueryRow(ctx, `SELECT t.key FROM memory_items m JOIN topics t ON t.id = m.topic_id
		WHERE m.project_id = $1 AND m.ref = $2 LIMIT 1`, sess.ProjectID, ref).Scan(&key)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("procurar assunto: %w", err)
	}
	return key, nil
}

// TopicPending diz se algum valor vigente do assunto tem uma troca esperando aprovação.
func (s *Store) TopicPending(ctx context.Context, sess Session, topic string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	var pending bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM memory_items m JOIN topics t ON t.id = m.topic_id
		WHERE m.project_id = $1 AND t.key = $2 AND `+current+` AND `+pendingChange+`)`, sess.ProjectID, withoutNUL(topic)).Scan(&pending); err != nil {
		return false, fmt.Errorf("procurar mudança pendente: %w", err)
	}
	return pending, nil
}

// Timeline sai em ordem cronológica; no corte, ficam os valores mais recentes.
func (s *Store) Timeline(ctx context.Context, sess Session, topic string, knownAt time.Time) ([]TimelineEntry, int, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	topic = withoutNUL(topic)
	var exists bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM topics WHERE project_id = $1 AND key = $2)`,
		sess.ProjectID, topic).Scan(&exists); err != nil {
		return nil, 0, fmt.Errorf("procurar assunto: %w", err)
	}
	if !exists {
		return nil, 0, ErrNotFound
	}
	var at *time.Time
	if !knownAt.IsZero() {
		at = &knownAt
	}
	rows, err := s.pool.Query(ctx, `SELECT ref, title, valid_from, valid_until, superseded_by, reason
		FROM mem_timeline($1, $2, coalesce($3::timestamptz, now()))`, sess.ProjectID, topic, at)
	if err != nil {
		return nil, 0, fmt.Errorf("ler linha do tempo: %w", err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[TimelineEntry])
	if err != nil {
		return nil, 0, fmt.Errorf("ler linha do tempo: %w", err)
	}
	slices.Reverse(found)
	kept, omitted := cut(found, timelineBudget, func(e TimelineEntry) int {
		if e.Reason != nil {
			return tokens(e.Title, *e.Reason) + 20
		}
		return tokens(e.Title) + 20
	})
	slices.Reverse(kept)
	return kept, omitted, nil
}

type Anchor struct {
	Path   string  `json:"path"`
	Symbol *string `json:"symbol"`
	State  string  `json:"state"`
}

type Item struct {
	Ref           int        `json:"ref"`
	Kind          string     `json:"kind"`
	Trust         string     `json:"trust"`
	Title         string     `json:"title"`
	Body          string     `json:"body"`
	ValidFrom     time.Time  `json:"valid_from"`
	ValidUntil    *time.Time `json:"valid_until"`
	NeedsReview   bool       `json:"needs_review"`
	PendingChange bool       `json:"pending_change"`
	Anchors       []Anchor   `json:"anchors"`
}

// Items devolve os itens na ordem pedida. Um item pendente ou recusado conta como não encontrado: não é memória ainda.
func (s *Store) Items(ctx context.Context, sess Session, refs []int) (found []Item, missing []int, omitted int, err error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	rows, err := s.pool.Query(ctx, `
		SELECT DISTINCT ON (m.ref) m.ref, m.kind::text, `+trust+`, m.title, m.body,
		       lower(m.valid_during), upper(m.valid_during), m.needs_review, `+pendingChange+` AND `+current+`,
		       coalesce((SELECT jsonb_agg(jsonb_build_object('path', c.rel_path, 'symbol', c.symbol, 'state', c.state)
		                                  ORDER BY c.rel_path, c.id)
		                   FROM code_anchors c WHERE c.lineage_id = m.lineage_id), '[]')
		  FROM memory_items m
		 WHERE m.project_id = $1 AND m.ref = ANY($2) AND m.status = 'active' AND upper_inf(m.recorded_during)
		 ORDER BY m.ref, lower(m.valid_during) DESC`, sess.ProjectID, refs)
	if err != nil {
		return nil, nil, 0, fmt.Errorf("ler itens: %w", err)
	}
	all, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Item])
	if err != nil {
		return nil, nil, 0, fmt.Errorf("ler itens: %w", err)
	}
	missing = []int{}
	for _, ref := range refs {
		if !slices.ContainsFunc(all, func(i Item) bool { return i.Ref == ref }) {
			missing = append(missing, ref)
		}
	}
	slices.SortFunc(all, func(a, b Item) int { return slices.Index(refs, a.Ref) - slices.Index(refs, b.Ref) })
	found, omitted = cut(all, getBudget, func(i Item) int { return tokens(i.Title, i.Body) + 20*len(i.Anchors) })
	return found, missing, omitted, nil
}

type Evidence struct {
	OccurredAt time.Time      `json:"occurred_at"`
	Agent      string         `json:"agent"`
	Source     string         `json:"source"`
	Quote      string         `json:"quote"`
	DiffStat   map[string]any `json:"diff_stat"` // any: estatística livre, definida pelo cliente no M2
}

func (s *Store) Evidence(ctx context.Context, sess Session, ref int) ([]Evidence, int, error) {
	if _, err := s.TopicOf(ctx, sess, ref); err != nil {
		return nil, 0, err
	}
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	rows, err := s.pool.Query(ctx, `
		SELECT e.occurred_at, e.agent::text, v.source::text, v.quote, e.diff_stat
		  FROM item_evidence v JOIN episodes e ON e.id = v.episode_id AND e.project_id = $1
		 WHERE v.lineage_id = (SELECT lineage_id FROM memory_items WHERE project_id = $1 AND ref = $2 LIMIT 1)
		 ORDER BY e.occurred_at DESC, v.quote`, sess.ProjectID, ref)
	if err != nil {
		return nil, 0, fmt.Errorf("ler evidência: %w", err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Evidence])
	if err != nil {
		return nil, 0, fmt.Errorf("ler evidência: %w", err)
	}
	kept, omitted := cut(found, evidenceBudget, func(e Evidence) int { return tokens(e.Quote) + 20 })
	return kept, omitted, nil
}

// Episode é um turno capturado. NoiseReason preenchido significa que o cliente o classificou como ruído.
type Episode struct {
	Key            string
	OccurredAt     time.Time
	UserIntent     string
	IntentPasted   bool
	AssistantFinal string
	Diff           string
	DiffStat       json.RawMessage
	Attribution    string
	NoiseReason    string
}

const modelKeyPrefix = "mcp:"

// RecordDecision guarda a decisão como episódio na fila. O prefixo "mcp:" marca que a citação veio do modelo, não do hook:
// a extração não pode tratá-la como fala comprovada do usuário.
func (s *Store) RecordDecision(ctx context.Context, sess Session, id Identity, clientKey, decision, quote string) (episode string, duplicate bool, err error) {
	return s.AddEpisode(ctx, sess, id, Episode{Key: modelKeyPrefix + clientKey, OccurredAt: time.Now(), UserIntent: quote,
		AssistantFinal: decision, DiffStat: json.RawMessage("{}"), Attribution: "agent"})
}

// AddEpisode repete o scrubber do cliente, que pode ser de uma versão antiga, e grava uma vez só por chave.
func (s *Store) AddEpisode(ctx context.Context, sess Session, id Identity, e Episode) (episode string, duplicate bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	redactions := 0
	clean := func(text string) string {
		text, hits := scrub.Text(withoutNUL(text))
		for _, n := range hits {
			redactions += n
		}
		return text
	}
	intent, final, diff := clean(e.UserIntent), clean(e.AssistantFinal), clean(e.Diff)
	state := "queued"
	if e.NoiseReason != "" {
		state, diff = "noise", ""
	}
	key := withoutNUL(e.Key)
	err = s.pool.QueryRow(ctx, `INSERT INTO episodes
		(project_id, module_id, ctx, agent, idempotency_key, occurred_at, user_intent, intent_pasted, assistant_final,
		 diff, diff_stat, attribution, redactions, state, noise_reason)
		VALUES ($1, $2, $3, $4::agent_kind, $5, least($6, now()), $7, $8, $9, $10, $11, $12, $13, $14::episode_state, nullif($15, ''))
		ON CONFLICT (project_id, idempotency_key) DO NOTHING RETURNING id::text`,
		sess.ProjectID, sess.ModuleID, sess.Ctx, id.Agent, key, e.OccurredAt, intent, e.IntentPasted, final,
		diff, e.DiffStat, e.Attribution, redactions, state, e.NoiseReason).Scan(&episode)
	if errors.Is(err, pgx.ErrNoRows) {
		duplicate = true
		err = s.pool.QueryRow(ctx, `SELECT id::text FROM episodes WHERE project_id = $1 AND idempotency_key = $2`,
			sess.ProjectID, key).Scan(&episode)
	}
	if err != nil {
		return "", false, fmt.Errorf("gravar episódio: %w", err)
	}
	if !duplicate && state == "queued" {
		s.notifyQueued()
	}
	return episode, duplicate, nil
}
