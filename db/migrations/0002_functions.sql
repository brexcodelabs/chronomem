-- Política de quarentena em um só lugar. O extrator nunca escolhe o status.
CREATE FUNCTION initial_status(p_kind item_kind, p_origin trust_origin, p_changes_existing boolean)
RETURNS item_status LANGUAGE sql IMMUTABLE AS $$
  SELECT CASE
    WHEN p_kind = 'BUSINESS_RULE'       THEN 'pending_approval'
    WHEN p_changes_existing             THEN 'pending_approval'
    WHEN p_origin = 'assistant_claim'   THEN 'pending_approval'
    ELSE 'active' END::item_status
$$;

CREATE FUNCTION propose_item(
  p_project uuid, p_topic_key text, p_module uuid, p_kind item_kind,
  p_title text, p_body text, p_reason text, p_origin trust_origin,
  p_confidence real, p_valid_from timestamptz, p_single_value boolean DEFAULT true
) RETURNS memory_items LANGUAGE plpgsql AS $$
DECLARE
  v_topic topics; v_ref integer; v_conflict boolean; v_id uuid := uuidv7(); v_row memory_items;
BEGIN
  -- Serializa as gravações do projeto e reserva a ref curta.
  UPDATE projects SET next_ref = next_ref + 1, index_epoch = index_epoch + 1
   WHERE id = p_project RETURNING next_ref - 1 INTO STRICT v_ref;

  INSERT INTO topics (project_id, key, single_value) VALUES (p_project, p_topic_key, p_single_value)
  ON CONFLICT (project_id, key) DO NOTHING;
  SELECT coalesce(t2.id, t1.id), t1.project_id, t1.key, coalesce(t2.single_value, t1.single_value), NULL
    INTO v_topic
    FROM topics t1 LEFT JOIN topics t2 ON t2.id = t1.merged_into
   WHERE t1.project_id = p_project AND t1.key = p_topic_key;

  SELECT EXISTS (
    SELECT 1 FROM memory_items m
     WHERE m.topic_id = v_topic.id AND m.scope_key = coalesce(p_module, p_project)
       AND m.status = 'active' AND upper_inf(m.recorded_during)
       AND m.valid_during && tstzrange(p_valid_from, NULL)
  ) AND v_topic.single_value INTO v_conflict;

  INSERT INTO memory_items (id, lineage_id, project_id, ref, topic_id, module_id, kind, status,
      single_value, title, body, reason, origin, confidence, valid_during)
  VALUES (v_id, v_id, p_project, v_ref, v_topic.id, p_module, p_kind,
      initial_status(p_kind, p_origin, v_conflict), v_topic.single_value,
      p_title, p_body, p_reason, p_origin, p_confidence, tstzrange(p_valid_from, NULL))
  RETURNING * INTO v_row;
  RETURN v_row;
END $$;

-- Aprovar: o fato antigo termina quando o novo COMEÇA A VALER, não quando alguém clicou.
CREATE FUNCTION approve_item(p_item uuid, p_actor text, p_valid_from timestamptz DEFAULT NULL)
RETURNS memory_items LANGUAGE plpgsql AS $$
DECLARE v_new memory_items; v_old memory_items; v_from timestamptz; v_now timestamptz := clock_timestamp();
BEGIN
  SELECT * INTO STRICT v_new FROM memory_items WHERE id = p_item FOR UPDATE;
  IF v_new.status <> 'pending_approval' THEN
    RAISE EXCEPTION 'item % está em %, esperado pending_approval', p_item, v_new.status USING ERRCODE = '55000';
  END IF;
  PERFORM 1 FROM projects WHERE id = v_new.project_id FOR UPDATE;
  v_from := coalesce(p_valid_from, lower(v_new.valid_during));

  IF v_new.single_value THEN
    FOR v_old IN
      SELECT * FROM memory_items m
       WHERE m.topic_id = v_new.topic_id AND m.scope_key = v_new.scope_key
         AND m.status = 'active' AND upper_inf(m.recorded_during)
         AND m.valid_during && tstzrange(v_from, NULL)
       FOR UPDATE
    LOOP
      UPDATE memory_items SET recorded_during = tstzrange(lower(recorded_during), v_now) WHERE id = v_old.id;
      IF lower(v_old.valid_during) < v_from THEN
        INSERT INTO memory_items (lineage_id, project_id, ref, topic_id, module_id, kind, status, single_value,
            title, body, reason, origin, confidence, valid_during, recorded_during, proposed_at,
            approved_by, approved_at, confirmations, last_confirmed, retrieval_count)
        VALUES (v_old.lineage_id, v_old.project_id, v_old.ref, v_old.topic_id, v_old.module_id, v_old.kind,
            'active', v_old.single_value, v_old.title, v_old.body, v_old.reason, v_old.origin, v_old.confidence,
            tstzrange(lower(v_old.valid_during), v_from), tstzrange(v_now, NULL), v_old.proposed_at,
            v_old.approved_by, v_old.approved_at, v_old.confirmations, v_old.last_confirmed, v_old.retrieval_count);
      END IF;
      INSERT INTO memory_edges (project_id, src, dst, kind)
      VALUES (v_new.project_id, v_new.lineage_id, v_old.lineage_id, 'SUPERSEDES') ON CONFLICT DO NOTHING;
    END LOOP;
  END IF;

  UPDATE memory_items SET status = 'active', approved_by = p_actor, approved_at = v_now,
         valid_during = tstzrange(v_from, NULL), recorded_during = tstzrange(v_now, NULL)
   WHERE id = p_item RETURNING * INTO v_new;
  INSERT INTO review_events (project_id, item_id, action, actor) VALUES (v_new.project_id, p_item, 'approve', p_actor);
  UPDATE projects SET index_epoch = index_epoch + 1 WHERE id = v_new.project_id;
  RETURN v_new;
END $$;

CREATE FUNCTION close_pending(p_item uuid, p_actor text, p_action text, p_note text DEFAULT NULL)
RETURNS void LANGUAGE plpgsql AS $$
DECLARE v_project uuid;
BEGIN
  IF p_action NOT IN ('reject', 'expire') THEN
    RAISE EXCEPTION 'ação inválida: %', p_action USING ERRCODE = '22023';
  END IF;
  UPDATE memory_items
     SET status = CASE p_action WHEN 'reject' THEN 'rejected' ELSE 'expired' END::item_status
   WHERE id = p_item AND status = 'pending_approval' RETURNING project_id INTO v_project;
  IF NOT FOUND THEN RAISE EXCEPTION 'item % não está pendente', p_item USING ERRCODE = '55000'; END IF;
  INSERT INTO review_events (project_id, item_id, action, actor, note)
  VALUES (v_project, p_item, p_action, p_actor, p_note);
  UPDATE projects SET index_epoch = index_epoch + 1 WHERE id = v_project;
END $$;

-- Linha do tempo. p_known_at responde "o que o sistema acreditava naquela data".
CREATE FUNCTION mem_timeline(p_project uuid, p_topic_key text, p_known_at timestamptz DEFAULT now())
RETURNS TABLE (ref integer, title text, body text, reason text, valid_from timestamptz,
               valid_until timestamptz, superseded_by integer, approved_by text, module text)
LANGUAGE sql STABLE AS $$
  SELECT m.ref, m.title, m.body, m.reason, lower(m.valid_during), upper(m.valid_during),
         (SELECT n.ref FROM memory_edges e JOIN memory_items n ON n.lineage_id = e.src
           WHERE e.dst = m.lineage_id AND e.kind = 'SUPERSEDES'
             AND n.status = 'active' AND n.recorded_during @> p_known_at
             AND lower(n.valid_during) = upper(m.valid_during)
           LIMIT 1),
         m.approved_by, pm.name
    FROM topics t0
    JOIN memory_items m ON m.topic_id = coalesce(t0.merged_into, t0.id)
    LEFT JOIN project_modules pm ON pm.id = m.module_id
   WHERE t0.project_id = p_project AND t0.key = p_topic_key
     AND m.status = 'active' AND m.recorded_during @> p_known_at
   ORDER BY lower(m.valid_during), m.ref
$$;

-- Busca híbrida: RRF de FTS, trigrama e vetor; decaimento só para o que envelhece.
CREATE FUNCTION mem_search(
  p_project uuid, p_query text, p_embedding halfvec(1024) DEFAULT NULL, p_model text DEFAULT NULL,
  p_module uuid DEFAULT NULL, p_valid_at timestamptz DEFAULT now(), p_limit integer DEFAULT 8,
  p_max_distance real DEFAULT 0.65
) RETURNS TABLE (ref integer, title text, kind item_kind, origin trust_origin, needs_review boolean,
                 token_cost integer, valid_from timestamptz, score double precision, found_by text[])
LANGUAGE sql STABLE
SET pg_trgm.word_similarity_threshold = 0.45
SET plan_cache_mode = force_custom_plan
AS $$
  WITH q AS (
    SELECT (
        nullif(replace(plainto_tsquery('portuguese', f_unaccent(p_query))::text, '&', '|'), '')::tsquery
     || nullif(replace(plainto_tsquery('simple', f_unaccent(f_split_ident(p_query)))::text, '&', '|'), '')::tsquery
    ) AS tsq
  ), lexical AS (
    SELECT m.id, row_number() OVER (ORDER BY ts_rank(m.search_doc, q.tsq, 1) DESC, m.id) AS rnk
      FROM memory_items m, q
     WHERE m.search_doc @@ q.tsq AND m.project_id = p_project AND m.status = 'active'
       AND upper_inf(m.recorded_during) AND m.valid_during @> p_valid_at
     ORDER BY rnk LIMIT 40
  ), fuzzy AS (
    SELECT m.id, row_number() OVER (ORDER BY word_similarity(p_query, m.title) DESC, m.id) AS rnk
      FROM memory_items m
     WHERE p_query <% m.title AND m.project_id = p_project AND m.status = 'active'
       AND upper_inf(m.recorded_during) AND m.valid_during @> p_valid_at
     ORDER BY rnk LIMIT 20
  ), semantic AS (
    SELECT s.id, row_number() OVER (ORDER BY s.dist, s.id) AS rnk
      FROM (SELECT m.id, e.embedding <=> p_embedding AS dist
              FROM item_embeddings e JOIN memory_items m ON m.id = e.item_id
             WHERE p_embedding IS NOT NULL AND e.project_id = p_project AND e.model = p_model
               AND m.status = 'active' AND upper_inf(m.recorded_during) AND m.valid_during @> p_valid_at
             ORDER BY dist LIMIT 40) s
     WHERE s.dist <= p_max_distance
  ), fused AS (
    SELECT u.id, sum(u.w / (60 + u.rnk)) AS rrf, array_agg(u.src ORDER BY u.src) AS found_by
      FROM (SELECT id, rnk, 1.0::float8 AS w, 'lexical' AS src FROM lexical
            UNION ALL SELECT id, rnk, 0.5, 'fuzzy'    FROM fuzzy
            UNION ALL SELECT id, rnk, 1.0, 'semantic' FROM semantic) u
     GROUP BY u.id
  )
  SELECT l.ref, l.title, l.kind, l.origin, l.needs_review, l.token_cost, lower(l.valid_during),
         f.rrf
         * CASE WHEN l.kind IN ('BUSINESS_RULE', 'ARCHITECTURE') THEN 1.0
                ELSE greatest(0.5, power(0.5, extract(epoch FROM now() - coalesce(l.last_confirmed, lower(l.valid_during)))
                                              / extract(epoch FROM interval '180 days'))) END
         * (1 + 0.05 * ln(1 + least(l.confirmations, 20)))
         * CASE WHEN p_module IS NOT NULL AND l.module_id = p_module THEN 1.15 ELSE 1.0 END AS score,
         f.found_by
    FROM fused f JOIN memory_items l ON l.id = f.id
   ORDER BY score DESC, l.ref LIMIT least(p_limit, 25)
$$;

-- Fecho transitivo limitado: do que depende (ou o que contradiz) um item.
CREATE FUNCTION mem_neighbors(p_lineage uuid, p_max_depth integer DEFAULT 2)
RETURNS TABLE (lineage_id uuid, kind edge_kind, depth integer) LANGUAGE sql STABLE AS $$
  WITH RECURSIVE walk AS (
    SELECT e.dst AS node, e.kind, 1 AS depth FROM memory_edges e WHERE e.src = p_lineage
    UNION ALL
    SELECT e.dst, e.kind, w.depth + 1 FROM walk w JOIN memory_edges e ON e.src = w.node
     WHERE w.depth < p_max_depth AND e.kind IN ('DEPENDS_ON', 'RELATES_TO')
  ) CYCLE node SET is_cycle USING path
  SELECT DISTINCT ON (node, kind) node, kind, depth FROM walk WHERE NOT is_cycle ORDER BY node, kind, depth
$$;
