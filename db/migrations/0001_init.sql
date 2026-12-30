-- ChronoMem: esquema base. PostgreSQL 18 + pgvector 0.8 ou mais novo.
CREATE EXTENSION IF NOT EXISTS vector;
CREATE EXTENSION IF NOT EXISTS pg_trgm;
CREATE EXTENSION IF NOT EXISTS btree_gist;
CREATE EXTENSION IF NOT EXISTS unaccent;

CREATE TYPE agent_kind    AS ENUM ('claude_code', 'codex', 'antigravity', 'human');
CREATE TYPE token_scope   AS ENUM ('agent', 'review');
CREATE TYPE item_kind     AS ENUM ('BUSINESS_RULE', 'ARCHITECTURE', 'FEATURE', 'BUGFIX_LESSON');
CREATE TYPE item_status   AS ENUM ('pending_approval', 'active', 'rejected', 'expired', 'retracted');
CREATE TYPE trust_origin  AS ENUM ('assistant_claim', 'code_diff', 'user_prompt', 'human_review');
CREATE TYPE episode_state AS ENUM ('queued', 'noise', 'extracted', 'failed');
CREATE TYPE edge_kind     AS ENUM ('SUPERSEDES', 'CONTRADICTS', 'DEPENDS_ON', 'RELATES_TO');
CREATE TYPE anchor_state  AS ENUM ('ok', 'moved', 'changed', 'missing');

-- unaccent() é STABLE; a coluna gerada exige IMMUTABLE. O dicionário vai explícito.
CREATE FUNCTION f_unaccent(text) RETURNS text
LANGUAGE sql IMMUTABLE PARALLEL SAFE STRICT
AS $$ SELECT public.unaccent('public.unaccent'::regdictionary, $1) $$;

-- Quebra camelCase, snake_case e caminhos: "calcMulta" encontra "multa".
CREATE FUNCTION f_split_ident(text) RETURNS text
LANGUAGE sql IMMUTABLE PARALLEL SAFE STRICT
AS $$ SELECT regexp_replace(regexp_replace($1, '([a-z0-9])([A-Z])', '\1 \2', 'g'), '[_/.:-]+', ' ', 'g') $$;

CREATE TABLE machines (
  id         uuid PRIMARY KEY DEFAULT uuidv7(),
  label      text NOT NULL UNIQUE,
  created_at timestamptz NOT NULL DEFAULT now(),
  revoked_at timestamptz
);

CREATE TABLE api_tokens (
  id           uuid PRIMARY KEY DEFAULT uuidv7(),
  machine_id   uuid NOT NULL REFERENCES machines(id) ON DELETE CASCADE,
  agent        agent_kind NOT NULL,
  scope        token_scope NOT NULL DEFAULT 'agent',
  token_sha256 bytea NOT NULL UNIQUE CHECK (octet_length(token_sha256) = 32),
  created_at   timestamptz NOT NULL DEFAULT now(),
  last_used_at timestamptz,
  expires_at   timestamptz NOT NULL DEFAULT now() + interval '180 days',
  revoked_at   timestamptz
);

CREATE TABLE projects (
  id           uuid PRIMARY KEY DEFAULT uuidv7(),
  slug         text NOT NULL UNIQUE CHECK (slug ~ '^[a-z0-9][a-z0-9-]{0,62}$'),
  display_name text NOT NULL,
  next_ref     integer NOT NULL DEFAULT 1,
  index_epoch  bigint NOT NULL DEFAULT 0,
  created_at   timestamptz NOT NULL DEFAULT now(),
  archived_at  timestamptz
);

CREATE TABLE project_modules (
  id         uuid PRIMARY KEY DEFAULT uuidv7(),
  project_id uuid NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  name       text NOT NULL,
  git_remote text,
  UNIQUE (project_id, name),
  UNIQUE (project_id, id)
);
CREATE INDEX project_modules_remote_idx ON project_modules (git_remote) WHERE git_remote IS NOT NULL;

-- Um módulo tem um caminho por máquina; o mesmo caminho nunca aponta para dois módulos.
CREATE TABLE module_paths (
  machine_id uuid NOT NULL REFERENCES machines(id) ON DELETE CASCADE,
  abs_path   text NOT NULL CHECK (abs_path <> '/' AND abs_path !~ '/$'),
  module_id  uuid NOT NULL REFERENCES project_modules(id) ON DELETE CASCADE,
  linked_by  text NOT NULL CHECK (linked_by IN ('anchor', 'auto', 'user')),
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (machine_id, abs_path)
);
CREATE INDEX module_paths_module_idx ON module_paths (module_id);

-- ctx = identificador opaco que o hook injeta e o modelo devolve nas tools.
CREATE TABLE agent_sessions (
  ctx               text PRIMARY KEY CHECK (ctx ~ '^cx_[a-z2-7]{16}$'),
  token_id          uuid NOT NULL REFERENCES api_tokens(id) ON DELETE CASCADE,
  project_id        uuid NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  module_id         uuid NOT NULL,
  agent             agent_kind NOT NULL,
  native_session_id text NOT NULL,
  started_at        timestamptz NOT NULL DEFAULT now(),
  last_seen_at      timestamptz NOT NULL DEFAULT now(),
  FOREIGN KEY (project_id, module_id) REFERENCES project_modules (project_id, id) ON DELETE CASCADE,
  UNIQUE (token_id, native_session_id, module_id)
);

-- Um episódio = um turno (pedido do usuário + diff + resposta final).
CREATE TABLE episodes (
  id              uuid PRIMARY KEY DEFAULT uuidv7(),
  project_id      uuid NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  module_id       uuid NOT NULL,
  ctx             text REFERENCES agent_sessions(ctx) ON DELETE SET NULL,
  agent           agent_kind NOT NULL,
  idempotency_key text NOT NULL,
  occurred_at     timestamptz NOT NULL,
  ingested_at     timestamptz NOT NULL DEFAULT now(),
  user_intent     text NOT NULL DEFAULT '',
  intent_pasted   boolean NOT NULL DEFAULT false,
  assistant_final text NOT NULL DEFAULT '',
  diff            text NOT NULL DEFAULT '',
  diff_stat       jsonb NOT NULL DEFAULT '{}',
  attribution     text NOT NULL DEFAULT 'agent' CHECK (attribution IN ('agent', 'mixed', 'ambient')),
  redactions      integer NOT NULL DEFAULT 0,
  state           episode_state NOT NULL DEFAULT 'queued',
  noise_reason    text,
  purged_at       timestamptz,
  FOREIGN KEY (project_id, module_id) REFERENCES project_modules (project_id, id) ON DELETE CASCADE,
  UNIQUE (project_id, idempotency_key)
);
CREATE INDEX episodes_recent_idx ON episodes (project_id, occurred_at DESC);
CREATE INDEX episodes_queue_idx  ON episodes (ingested_at) WHERE state = 'queued';

CREATE TABLE topics (
  id           uuid PRIMARY KEY DEFAULT uuidv7(),
  project_id   uuid NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  key          text NOT NULL CHECK (key ~ '^[a-z0-9]+(\.[a-z0-9-]+){0,4}$'),
  single_value boolean NOT NULL DEFAULT true,
  merged_into  uuid REFERENCES topics(id),
  UNIQUE (project_id, key),
  UNIQUE (project_id, id)
);

CREATE TABLE memory_items (
  id              uuid PRIMARY KEY DEFAULT uuidv7(),
  lineage_id      uuid NOT NULL,
  project_id      uuid NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  ref             integer NOT NULL,
  topic_id        uuid NOT NULL,
  module_id       uuid,
  scope_key       uuid GENERATED ALWAYS AS (coalesce(module_id, project_id)) STORED,
  kind            item_kind NOT NULL,
  status          item_status NOT NULL,
  single_value    boolean NOT NULL,
  title           text NOT NULL CHECK (char_length(title) BETWEEN 3 AND 120),
  body            text NOT NULL CHECK (char_length(body) BETWEEN 3 AND 4000),
  reason          text,
  origin          trust_origin NOT NULL,
  confidence      real NOT NULL CHECK (confidence BETWEEN 0 AND 1),
  -- tempo de validade: quando o fato vale no mundo
  valid_during    tstzrange NOT NULL CHECK (NOT isempty(valid_during) AND lower(valid_during) IS NOT NULL),
  -- tempo de registro: quando o sistema acreditou nesta linha
  recorded_during tstzrange NOT NULL DEFAULT tstzrange(now(), NULL),
  proposed_at     timestamptz NOT NULL DEFAULT now(),
  approved_by     text,
  approved_at     timestamptz,
  needs_review    boolean NOT NULL DEFAULT false,
  confirmations   integer NOT NULL DEFAULT 0,
  last_confirmed  timestamptz,
  retrieval_count integer NOT NULL DEFAULT 0,
  token_cost      integer GENERATED ALWAYS AS (((char_length(title) + char_length(body)) / 4) + 8) STORED,
  search_doc      tsvector GENERATED ALWAYS AS (
      setweight(to_tsvector('portuguese', f_unaccent(title)), 'A')
   || setweight(to_tsvector('simple',     f_unaccent(f_split_ident(title))), 'A')
   || setweight(to_tsvector('portuguese', f_unaccent(body)), 'B')
   || setweight(to_tsvector('simple',     f_unaccent(f_split_ident(body))), 'C')
  ) STORED,
  FOREIGN KEY (project_id, topic_id)  REFERENCES topics (project_id, id),
  FOREIGN KEY (project_id, module_id) REFERENCES project_modules (project_id, id),
  -- Invariante 1: regra de negócio nunca fica ativa sem humano.
  CONSTRAINT rule_needs_human CHECK (
    NOT (kind = 'BUSINESS_RULE' AND status = 'active' AND approved_by IS NULL)),
  -- Invariante 2: alegação do assistente nunca vira memória ativa sozinha.
  CONSTRAINT claim_needs_human CHECK (
    NOT (origin = 'assistant_claim' AND status = 'active' AND approved_by IS NULL)),
  -- Invariante 3: um único valor por tópico, escopo e instante.
  CONSTRAINT one_truth_per_topic EXCLUDE USING gist (
    topic_id WITH =, scope_key WITH =, valid_during WITH &&
  ) WHERE (single_value AND status = 'active' AND upper_inf(recorded_during))
);
CREATE UNIQUE INDEX memory_items_open_ref_idx ON memory_items (project_id, ref, lower(valid_during))
  WHERE upper_inf(recorded_during);
CREATE INDEX memory_items_current_idx ON memory_items (project_id, kind)
  WHERE status = 'active' AND upper_inf(recorded_during) AND upper_inf(valid_during);
CREATE INDEX memory_items_pending_idx ON memory_items (project_id, proposed_at) WHERE status = 'pending_approval';
CREATE INDEX memory_items_topic_idx   ON memory_items (topic_id, lower(valid_during));
CREATE INDEX memory_items_lineage_idx ON memory_items (lineage_id);
CREATE INDEX memory_items_fts_idx     ON memory_items USING gin (search_doc);
CREATE INDEX memory_items_trgm_idx    ON memory_items USING gin (title gin_trgm_ops);

CREATE TABLE item_evidence (
  lineage_id uuid NOT NULL,
  episode_id uuid NOT NULL REFERENCES episodes(id) ON DELETE RESTRICT,
  source     trust_origin NOT NULL,
  quote      text NOT NULL CHECK (char_length(quote) BETWEEN 8 AND 600),
  PRIMARY KEY (lineage_id, episode_id, quote)
);
CREATE INDEX item_evidence_episode_idx ON item_evidence (episode_id);

-- Arestas ligam linhagens, não versões: sobrevivem ao recorte bi-temporal.
CREATE TABLE memory_edges (
  project_id uuid NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  src        uuid NOT NULL,
  dst        uuid NOT NULL,
  kind       edge_kind NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (src, dst, kind),
  CHECK (src <> dst)
);
CREATE INDEX memory_edges_dst_idx ON memory_edges (dst, kind);

CREATE TABLE code_anchors (
  id            uuid PRIMARY KEY DEFAULT uuidv7(),
  lineage_id    uuid NOT NULL,
  module_id     uuid NOT NULL REFERENCES project_modules(id) ON DELETE CASCADE,
  rel_path      text NOT NULL CHECK (rel_path !~ '^/' AND rel_path !~ '(^|/)\.\.(/|$)'),
  symbol        text,
  file_hash     bytea NOT NULL,
  snippet_hash  bytea NOT NULL,
  fingerprint   bigint[] NOT NULL,
  state         anchor_state NOT NULL DEFAULT 'ok',
  checked_at    timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX code_anchors_lineage_idx ON code_anchors (lineage_id);
CREATE INDEX code_anchors_module_idx  ON code_anchors (module_id, rel_path);

-- Uma linha por modelo: trocar de modelo não apaga o índice antigo.
CREATE TABLE item_embeddings (
  item_id    uuid NOT NULL REFERENCES memory_items(id) ON DELETE CASCADE,
  project_id uuid NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  model      text NOT NULL,
  embedding  halfvec(1024) NOT NULL,
  PRIMARY KEY (item_id, model)
);
CREATE INDEX item_embeddings_project_idx ON item_embeddings (project_id, model);

CREATE TABLE rule_checks (
  id         uuid PRIMARY KEY DEFAULT uuidv7(),
  lineage_id uuid NOT NULL,
  module_id  uuid REFERENCES project_modules(id) ON DELETE CASCADE,
  mode       text NOT NULL CHECK (mode IN ('must_match', 'must_not_match')),
  path_glob  text NOT NULL,
  pattern    text NOT NULL CHECK (char_length(pattern) <= 300)
);

CREATE TABLE review_events (
  id         uuid PRIMARY KEY DEFAULT uuidv7(),
  project_id uuid NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  item_id    uuid NOT NULL REFERENCES memory_items(id) ON DELETE CASCADE,
  action     text NOT NULL CHECK (action IN ('approve', 'reject', 'expire', 'retract', 'flag', 'clear_flag')),
  actor      text NOT NULL,
  note       text,
  at         timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE llm_calls (
  id            uuid PRIMARY KEY DEFAULT uuidv7(),
  episode_id    uuid REFERENCES episodes(id) ON DELETE SET NULL,
  purpose       text NOT NULL CHECK (purpose IN ('triage', 'extract', 'consolidate', 'embed')),
  model         text NOT NULL,
  provider      text,
  input_tokens  integer NOT NULL,
  output_tokens integer NOT NULL,
  cost_usd      numeric(12, 8) NOT NULL,
  latency_ms    integer NOT NULL,
  at            timestamptz NOT NULL DEFAULT now()
);
