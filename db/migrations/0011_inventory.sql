-- Assunto parecido só é dúvida quando os dois guardam um valor único. "funcionarios.api" e "funcionarios.tela" são dois itens do
-- inventário, e segurar o segundo encheria a fila de decisões. Só muda a condição de v_similar; o resto é o da 0003.
CREATE OR REPLACE FUNCTION propose_item(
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
    IF NOT v_known AND p_single_value THEN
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
