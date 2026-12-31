-- M3: fila de extração, proposta com alvo e revisão. A tabela episodes é a própria fila.
ALTER TABLE episodes
  ADD COLUMN attempts        integer NOT NULL DEFAULT 0,
  ADD COLUMN next_attempt_at timestamptz NOT NULL DEFAULT now(),
  ADD COLUMN extraction_note text;

ALTER TABLE memory_items
  ADD COLUMN supersedes    uuid,                       -- linhagem que a proposta troca, quando o extrator apontou uma
  ADD COLUMN similar_topic uuid REFERENCES topics(id); -- "é o mesmo assunto?", respondido na revisão

CREATE FUNCTION f_same_text(text) RETURNS text LANGUAGE sql IMMUTABLE PARALLEL SAFE STRICT
AS $$ SELECT lower(public.f_unaccent(btrim(regexp_replace($1, '\s+', ' ', 'g')))) $$;

-- Trocar a assinatura exige apagar a antiga: as duas juntas deixariam a chamada ambígua.
DROP FUNCTION propose_item(uuid, text, uuid, item_kind, text, text, text, trust_origin, real, timestamptz, boolean);

CREATE FUNCTION propose_item(
  p_project uuid, p_topic_key text, p_module uuid, p_kind item_kind,
  p_title text, p_body text, p_reason text, p_origin trust_origin,
  p_confidence real, p_valid_from timestamptz, p_single_value boolean DEFAULT true,
  p_target_ref integer DEFAULT NULL, p_contradicts boolean DEFAULT false, p_force_review boolean DEFAULT false
) RETURNS memory_items LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  v_topic topics; v_target memory_items; v_row memory_items; v_similar uuid; v_known boolean;
  v_conflict boolean; v_id uuid := uuidv7(); v_ref integer; v_scope uuid;
BEGIN
  -- Serializa as gravações do projeto. Toda função de escrita trava o projeto antes dos itens.
  PERFORM 1 FROM projects WHERE id = p_project FOR UPDATE;
  IF NOT FOUND THEN RAISE EXCEPTION 'projeto % não existe', p_project USING ERRCODE = 'P0002'; END IF;

  IF p_target_ref IS NOT NULL THEN
    SELECT * INTO v_target FROM memory_items m
     WHERE m.project_id = p_project AND m.ref = p_target_ref AND m.status = 'active' AND upper_inf(m.recorded_during)
     ORDER BY lower(m.valid_during) DESC LIMIT 1;
  END IF;

  IF v_target.id IS NOT NULL THEN
    -- O alvo define assunto, escopo e tipo: o modelo não pode rebaixar uma regra trocando o tipo dela.
    SELECT * INTO STRICT v_topic FROM topics WHERE id = v_target.topic_id;
    p_module := v_target.module_id;
    p_kind := v_target.kind;
  ELSE
    SELECT EXISTS (SELECT 1 FROM topics WHERE project_id = p_project AND key = p_topic_key) INTO v_known;
    IF NOT v_known THEN
      SELECT t.id INTO v_similar FROM topics t
       WHERE t.project_id = p_project AND t.merged_into IS NULL
         AND EXISTS (SELECT 1 FROM memory_items m WHERE m.topic_id = t.id AND m.status = 'active' AND upper_inf(m.recorded_during))
         AND similarity(t.key, p_topic_key) >= 0.6
       ORDER BY similarity(t.key, p_topic_key) DESC, t.key LIMIT 1;
    END IF;
    INSERT INTO topics (project_id, key, single_value) VALUES (p_project, p_topic_key, p_single_value)
    ON CONFLICT (project_id, key) DO NOTHING;
    SELECT t2.* INTO STRICT v_topic FROM topics t1 JOIN topics t2 ON t2.id = coalesce(t1.merged_into, t1.id)
     WHERE t1.project_id = p_project AND t1.key = p_topic_key;
  END IF;
  v_scope := coalesce(p_module, p_project);

  -- O mesmo texto já vigente ou já na fila de revisão não vira outro item.
  SELECT * INTO v_row FROM memory_items m
   WHERE m.topic_id = v_topic.id AND m.scope_key = v_scope AND upper_inf(m.recorded_during) AND upper_inf(m.valid_during)
     AND m.status IN ('active', 'pending_approval')
     AND f_same_text(m.title) = f_same_text(p_title) AND f_same_text(m.body) = f_same_text(p_body)
   ORDER BY m.status LIMIT 1;
  IF FOUND THEN
    IF p_origin <> 'assistant_claim' THEN
      UPDATE memory_items SET confirmations = confirmations + 1, last_confirmed = now() WHERE id = v_row.id RETURNING * INTO v_row;
    END IF;
    RETURN v_row;
  END IF;

  SELECT v_topic.single_value AND EXISTS (
    SELECT 1 FROM memory_items m
     WHERE m.topic_id = v_topic.id AND m.scope_key = v_scope AND m.status = 'active' AND upper_inf(m.recorded_during)
       AND m.valid_during && tstzrange(p_valid_from, NULL)) INTO v_conflict;

  UPDATE projects SET next_ref = next_ref + 1, index_epoch = index_epoch + 1 WHERE id = p_project
  RETURNING next_ref - 1 INTO STRICT v_ref;
  INSERT INTO memory_items (id, lineage_id, project_id, ref, topic_id, module_id, kind, status,
      single_value, title, body, reason, origin, confidence, valid_during, supersedes, similar_topic)
  VALUES (v_id, v_id, p_project, v_ref, v_topic.id, p_module, p_kind,
      initial_status(p_kind, p_origin, v_conflict OR v_target.id IS NOT NULL OR p_force_review OR v_similar IS NOT NULL),
      v_topic.single_value, p_title, p_body, p_reason, p_origin, p_confidence, tstzrange(p_valid_from, NULL),
      v_target.lineage_id, v_similar)
  RETURNING * INTO v_row;

  IF p_contradicts AND v_target.id IS NOT NULL THEN
    UPDATE memory_items SET needs_review = true WHERE id = v_target.id;
    INSERT INTO memory_edges (project_id, src, dst, kind) VALUES (p_project, v_id, v_target.lineage_id, 'CONTRADICTS');
    INSERT INTO review_events (project_id, item_id, action, actor) VALUES (p_project, v_target.id, 'flag', 'extrator');
  END IF;
  RETURN v_row;
END $$;

-- Alegação do assistente não confirma nada: o agente lê a memória e a repetiria como prova dela mesma.
CREATE FUNCTION confirm_item(p_project uuid, p_ref integer, p_origin trust_origin) RETURNS uuid
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE v_lineage uuid;
BEGIN
  IF p_origin = 'assistant_claim' THEN RETURN NULL; END IF;
  PERFORM 1 FROM projects WHERE id = p_project FOR UPDATE;
  UPDATE memory_items SET confirmations = confirmations + 1, last_confirmed = now()
   WHERE project_id = p_project AND ref = p_ref AND status = 'active'
     AND upper_inf(recorded_during) AND upper_inf(valid_during)
  RETURNING lineage_id INTO v_lineage;
  RETURN v_lineage;
END $$;

CREATE FUNCTION add_evidence(p_lineage uuid, p_episode uuid, p_source trust_origin, p_quote text) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  -- A citação de um projeto nunca pode sustentar um item de outro.
  IF NOT EXISTS (SELECT 1 FROM memory_items m JOIN episodes e ON e.project_id = m.project_id
                  WHERE m.lineage_id = p_lineage AND e.id = p_episode) THEN
    RAISE EXCEPTION 'episódio e item são de projetos diferentes' USING ERRCODE = '23503';
  END IF;
  INSERT INTO item_evidence (lineage_id, episode_id, source, quote)
  VALUES (p_lineage, p_episode, p_source, p_quote) ON CONFLICT DO NOTHING;
END $$;

-- A dúvida só some quando a última contradição aberta contra o item é resolvida.
CREATE FUNCTION clear_contradictions(p_lineage uuid, p_actor text) RETURNS void
LANGUAGE sql SET search_path = public, pg_temp AS $$
  WITH cleared AS (
    UPDATE memory_items o SET needs_review = false
      FROM memory_edges e
     WHERE e.src = p_lineage AND e.kind = 'CONTRADICTS' AND o.lineage_id = e.dst
       AND o.needs_review AND upper_inf(o.recorded_during)
       AND NOT EXISTS (SELECT 1 FROM memory_edges e2 JOIN memory_items p ON p.lineage_id = e2.src
                        WHERE e2.dst = e.dst AND e2.kind = 'CONTRADICTS' AND e2.src <> p_lineage
                          AND p.status = 'pending_approval')
    RETURNING o.id, o.project_id)
  INSERT INTO review_events (project_id, item_id, action, actor) SELECT project_id, id, 'clear_flag', p_actor FROM cleared
$$;

DROP FUNCTION approve_item(uuid, text, timestamptz);
-- Aprovar: o fato antigo termina quando o novo COMEÇA A VALER, não quando alguém clicou.
CREATE FUNCTION approve_item(p_item uuid, p_actor text, p_valid_from timestamptz DEFAULT NULL, p_same_topic boolean DEFAULT false)
RETURNS memory_items LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE v_new memory_items; v_old memory_items; v_from timestamptz; v_now timestamptz; v_from_topic uuid;
BEGIN
  PERFORM 1 FROM projects WHERE id = (SELECT project_id FROM memory_items WHERE id = p_item) FOR UPDATE;
  SELECT * INTO STRICT v_new FROM memory_items WHERE id = p_item FOR UPDATE;
  IF v_new.status <> 'pending_approval' THEN
    RAISE EXCEPTION 'item % está em %, esperado pending_approval', p_item, v_new.status USING ERRCODE = '55000';
  END IF;
  v_now := clock_timestamp(); -- depois da trava: antes dela, poderia ficar atrás de uma gravação concorrente
  v_from := coalesce(p_valid_from, lower(v_new.valid_during));

  IF p_same_topic AND v_new.similar_topic IS NOT NULL THEN
    v_from_topic := v_new.topic_id;
    SELECT t.id, t.single_value INTO STRICT v_new.topic_id, v_new.single_value
      FROM topics s JOIN topics t ON t.id = coalesce(s.merged_into, s.id) WHERE s.id = v_new.similar_topic;
    UPDATE memory_items SET topic_id = v_new.topic_id, single_value = v_new.single_value WHERE id = p_item;
    -- As próximas extrações com o nome novo caem no assunto antigo.
    UPDATE topics SET merged_into = v_new.topic_id
     WHERE id = v_from_topic AND NOT EXISTS (SELECT 1 FROM memory_items WHERE topic_id = v_from_topic);
  END IF;

  FOR v_old IN
    SELECT * FROM memory_items m
     WHERE m.project_id = v_new.project_id AND m.status = 'active' AND upper_inf(m.recorded_during)
       AND m.valid_during && tstzrange(v_from, NULL)
       AND ((v_new.single_value AND m.topic_id = v_new.topic_id AND m.scope_key = v_new.scope_key)
            OR m.lineage_id = v_new.supersedes)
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

  UPDATE memory_items SET status = 'active', approved_by = p_actor, approved_at = v_now,
         valid_during = tstzrange(v_from, NULL), recorded_during = tstzrange(v_now, NULL)
   WHERE id = p_item RETURNING * INTO v_new;
  PERFORM clear_contradictions(v_new.lineage_id, p_actor);
  INSERT INTO review_events (project_id, item_id, action, actor) VALUES (v_new.project_id, p_item, 'approve', p_actor);
  UPDATE projects SET index_epoch = index_epoch + 1 WHERE id = v_new.project_id;
  RETURN v_new;
END $$;

CREATE OR REPLACE FUNCTION close_pending(p_item uuid, p_actor text, p_action text, p_note text DEFAULT NULL)
RETURNS void LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE v_item memory_items;
BEGIN
  IF p_action NOT IN ('reject', 'expire') THEN
    RAISE EXCEPTION 'ação inválida: %', p_action USING ERRCODE = '22023';
  END IF;
  PERFORM 1 FROM projects WHERE id = (SELECT project_id FROM memory_items WHERE id = p_item) FOR UPDATE;
  UPDATE memory_items
     SET status = CASE p_action WHEN 'reject' THEN 'rejected' ELSE 'expired' END::item_status
   WHERE id = p_item AND status = 'pending_approval' RETURNING * INTO v_item;
  IF NOT FOUND THEN RAISE EXCEPTION 'item % não está pendente', p_item USING ERRCODE = '55000'; END IF;
  PERFORM clear_contradictions(v_item.lineage_id, p_actor);
  INSERT INTO review_events (project_id, item_id, action, actor, note)
  VALUES (v_item.project_id, p_item, p_action, p_actor, p_note);
  UPDATE projects SET index_epoch = index_epoch + 1 WHERE id = v_item.project_id;
END $$;

CREATE FUNCTION expire_pending(p_age interval) RETURNS integer
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE v_id uuid; v_count integer := 0;
BEGIN
  FOR v_id IN SELECT id FROM memory_items WHERE status = 'pending_approval' AND proposed_at < now() - p_age ORDER BY project_id, id LOOP
    PERFORM close_pending(v_id, 'sistema', 'expire');
    v_count := v_count + 1;
  END LOOP;
  RETURN v_count;
END $$;

-- Retirar um item errado: ele sai da memória, mas a linha do tempo de registro ainda mostra em que o sistema acreditou.
CREATE FUNCTION retract_item(p_item uuid, p_actor text) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE v_old memory_items; v_now timestamptz;
BEGIN
  PERFORM 1 FROM projects WHERE id = (SELECT project_id FROM memory_items WHERE id = p_item) FOR UPDATE;
  v_now := clock_timestamp();
  UPDATE memory_items SET recorded_during = tstzrange(lower(recorded_during), v_now)
   WHERE id = p_item AND status = 'active' AND upper_inf(recorded_during) RETURNING * INTO v_old;
  IF NOT FOUND THEN RAISE EXCEPTION 'item % não está ativo', p_item USING ERRCODE = '55000'; END IF;
  INSERT INTO memory_items (lineage_id, project_id, ref, topic_id, module_id, kind, status, single_value,
      title, body, reason, origin, confidence, valid_during, recorded_during, proposed_at, approved_by, approved_at)
  VALUES (v_old.lineage_id, v_old.project_id, v_old.ref, v_old.topic_id, v_old.module_id, v_old.kind, 'retracted',
      v_old.single_value, v_old.title, v_old.body, v_old.reason, v_old.origin, v_old.confidence, v_old.valid_during,
      tstzrange(v_now, NULL), v_old.proposed_at, v_old.approved_by, v_old.approved_at);
  INSERT INTO review_events (project_id, item_id, action, actor) VALUES (v_old.project_id, p_item, 'retract', p_actor);
  UPDATE projects SET index_epoch = index_epoch + 1 WHERE id = v_old.project_id;
END $$;

-- O Postgres libera EXECUTE para todos por padrão. Só o papel do servidor recebe de volta, em internal/migrate/role.go.
REVOKE EXECUTE ON FUNCTION
  propose_item(uuid, text, uuid, item_kind, text, text, text, trust_origin, real, timestamptz, boolean, integer, boolean, boolean),
  confirm_item(uuid, integer, trust_origin), add_evidence(uuid, uuid, trust_origin, text), clear_contradictions(uuid, text),
  approve_item(uuid, text, timestamptz, boolean), close_pending(uuid, text, text, text), expire_pending(interval),
  retract_item(uuid, text) FROM PUBLIC;
