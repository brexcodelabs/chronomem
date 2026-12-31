-- Decisão de 31/12/2026: a regra que o usuário dita no pedido vale na hora. A pessoa que a regra exige é quem ditou;
-- o servidor confere no texto do pedido se o valor está lá (extractor.Item.Dictated) e o painel permite desfazer.
CREATE FUNCTION accept_dictated(p_item uuid, p_episode uuid) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE v_new memory_items; v_id uuid;
BEGIN
  PERFORM 1 FROM projects WHERE id = (SELECT project_id FROM memory_items WHERE id = p_item) FOR UPDATE;
  SELECT * INTO v_new FROM memory_items WHERE id = p_item AND status = 'pending_approval' FOR UPDATE;
  IF NOT FOUND THEN RETURN false; END IF;
  -- Texto colado, decisão enviada pelo modelo e contradição sem explicação continuam esperando.
  IF NOT EXISTS (SELECT 1 FROM item_evidence v JOIN episodes e ON e.id = v.episode_id
                  WHERE v.lineage_id = v_new.lineage_id AND v.episode_id = p_episode AND v.source = 'user_prompt'
                    AND NOT e.intent_pasted AND e.idempotency_key NOT LIKE 'mcp:%')
     OR EXISTS (SELECT 1 FROM memory_edges WHERE src = v_new.lineage_id AND kind = 'CONTRADICTS') THEN
    RETURN false;
  END IF;
  -- Turno atrasado de outra máquina não pode apagar um valor mais novo.
  IF EXISTS (SELECT 1 FROM memory_items m
              WHERE m.project_id = v_new.project_id AND m.status = 'active' AND upper_inf(m.recorded_during)
                AND lower(m.valid_during) >= lower(v_new.valid_during)
                AND ((v_new.single_value AND m.topic_id = v_new.topic_id AND m.scope_key = v_new.scope_key)
                     OR m.lineage_id = v_new.supersedes)) THEN
    RETURN false;
  END IF;
  PERFORM approve_item(p_item, 'ditado');
  -- O que esperava sobre o mesmo assunto ficou velho: aprovar depois traria de volta um valor antigo.
  FOR v_id IN
    SELECT w.id FROM memory_items w
     WHERE w.project_id = v_new.project_id AND w.status = 'pending_approval' AND lower(w.valid_during) <= lower(v_new.valid_during)
       AND (w.supersedes = v_new.supersedes
            OR (v_new.single_value AND w.topic_id = v_new.topic_id AND w.scope_key = v_new.scope_key))
  LOOP
    PERFORM close_pending(v_id, 'ditado', 'expire', 'o usuário ditou um valor mais novo');
  END LOOP;
  RETURN true;
END $$;

-- Desfazer só vale para o que entrou sem revisão: tira o item e reabre o valor que ele tinha encerrado.
CREATE FUNCTION undo_dictated(p_item uuid, p_actor text) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE v_new memory_items; v_old memory_items; v_now timestamptz;
BEGIN
  PERFORM 1 FROM projects WHERE id = (SELECT project_id FROM memory_items WHERE id = p_item) FOR UPDATE;
  SELECT * INTO v_new FROM memory_items
   WHERE id = p_item AND status = 'active' AND approved_by = 'ditado' AND upper_inf(recorded_during) AND upper_inf(valid_during);
  IF NOT FOUND THEN RAISE EXCEPTION 'item % não pode ser desfeito', p_item USING ERRCODE = '55000'; END IF;
  PERFORM retract_item(p_item, p_actor);
  v_now := clock_timestamp();
  FOR v_old IN
    SELECT m.* FROM memory_items m JOIN memory_edges e ON e.dst = m.lineage_id AND e.src = v_new.lineage_id AND e.kind = 'SUPERSEDES'
     WHERE m.status = 'active' AND upper_inf(m.recorded_during) AND upper(m.valid_during) = lower(v_new.valid_during)
     FOR UPDATE OF m
  LOOP
    UPDATE memory_items SET recorded_during = tstzrange(lower(recorded_during), v_now) WHERE id = v_old.id;
    INSERT INTO memory_items (lineage_id, project_id, ref, topic_id, module_id, kind, status, single_value,
        title, body, reason, origin, confidence, valid_during, recorded_during, proposed_at,
        approved_by, approved_at, confirmations, last_confirmed, retrieval_count)
    VALUES (v_old.lineage_id, v_old.project_id, v_old.ref, v_old.topic_id, v_old.module_id, v_old.kind,
        'active', v_old.single_value, v_old.title, v_old.body, v_old.reason, v_old.origin, v_old.confidence,
        tstzrange(lower(v_old.valid_during), NULL), tstzrange(v_now, NULL), v_old.proposed_at,
        v_old.approved_by, v_old.approved_at, v_old.confirmations, v_old.last_confirmed, v_old.retrieval_count);
    PERFORM refresh_needs_review(v_old.lineage_id, p_actor);
  END LOOP;
END $$;

REVOKE EXECUTE ON FUNCTION accept_dictated(uuid, uuid), undo_dictated(uuid, text) FROM PUBLIC;
