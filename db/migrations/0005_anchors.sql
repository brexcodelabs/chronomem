-- M4: âncoras, drift, reancoragem e purge. Nenhuma versão anterior gravava em code_anchors.
-- O cliente calcula hash e impressão digital a partir do trecho; guardar os três seria repetir o mesmo dado.
ALTER TABLE code_anchors
  DROP COLUMN file_hash,
  DROP COLUMN snippet_hash,
  DROP COLUMN fingerprint,
  ADD COLUMN snippet    text NOT NULL CHECK (char_length(snippet) BETWEEN 3 AND 2000),
  ADD COLUMN candidate  text CHECK (char_length(candidate) BETWEEN 3 AND 2000),       -- trecho atual, quando mudou
  ADD COLUMN machine_id uuid REFERENCES machines(id) ON DELETE SET NULL,              -- última máquina que viu o trecho
  ADD COLUMN episode_id uuid REFERENCES episodes(id) ON DELETE SET NULL,
  ADD CONSTRAINT code_anchors_path_size CHECK (char_length(rel_path) BETWEEN 1 AND 1000),
  ADD CONSTRAINT code_anchors_once UNIQUE (lineage_id, module_id, rel_path, snippet);

-- Contradição aberta e código que mudou marcam o mesmo item: um motivo resolvido não apaga o outro.
CREATE FUNCTION refresh_needs_review(p_lineage uuid, p_actor text) RETURNS void
LANGUAGE plpgsql SET search_path = public, pg_temp AS $$
DECLARE v_doubt boolean;
BEGIN
  v_doubt := EXISTS (SELECT 1 FROM memory_edges e JOIN memory_items p ON p.lineage_id = e.src
                      WHERE e.dst = p_lineage AND e.kind = 'CONTRADICTS' AND p.status = 'pending_approval')
          OR EXISTS (SELECT 1 FROM code_anchors WHERE lineage_id = p_lineage AND state IN ('changed', 'missing'));
  WITH touched AS (
    UPDATE memory_items SET needs_review = v_doubt
     WHERE lineage_id = p_lineage AND upper_inf(recorded_during) AND needs_review <> v_doubt
    RETURNING id, project_id)
  INSERT INTO review_events (project_id, item_id, action, actor)
  SELECT project_id, id, CASE WHEN v_doubt THEN 'flag' ELSE 'clear_flag' END, p_actor FROM touched;
END $$;

CREATE OR REPLACE FUNCTION clear_contradictions(p_lineage uuid, p_actor text) RETURNS void
LANGUAGE sql SET search_path = public, pg_temp AS $$
  SELECT refresh_needs_review(e.dst, p_actor) FROM memory_edges e WHERE e.src = p_lineage AND e.kind = 'CONTRADICTS'
$$;

-- p_replace troca as âncoras que já não batem: o usuário acabou de confirmar a regra e o código novo dela veio junto.
CREATE FUNCTION add_anchor(p_lineage uuid, p_episode uuid, p_path text, p_snippet text, p_replace boolean) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE v_project uuid; v_module uuid; v_machine uuid;
BEGIN
  SELECT e.project_id, e.module_id, t.machine_id INTO v_project, v_module, v_machine
    FROM episodes e LEFT JOIN agent_sessions s ON s.ctx = e.ctx LEFT JOIN api_tokens t ON t.id = s.token_id
   WHERE e.id = p_episode;
  PERFORM 1 FROM projects WHERE id = v_project FOR UPDATE;
  IF NOT EXISTS (SELECT 1 FROM memory_items WHERE lineage_id = p_lineage AND project_id = v_project) THEN
    RAISE EXCEPTION 'episódio e item são de projetos diferentes' USING ERRCODE = '23503';
  END IF;
  IF p_replace THEN
    DELETE FROM code_anchors WHERE lineage_id = p_lineage AND module_id = v_module AND state IN ('changed', 'missing');
  END IF;
  IF (SELECT count(*) FROM code_anchors WHERE lineage_id = p_lineage) < 6 THEN
    INSERT INTO code_anchors (lineage_id, module_id, rel_path, snippet, machine_id, episode_id)
    VALUES (p_lineage, v_module, p_path, p_snippet, v_machine, p_episode) ON CONFLICT DO NOTHING;
  END IF;
  PERFORM refresh_needs_review(p_lineage, 'extrator');
  UPDATE projects SET index_epoch = index_epoch + 1 WHERE id = v_project;
END $$;

-- Âncora de outro módulo ou já trocada é ignorada: o cliente pode estar com uma lista antiga.
CREATE FUNCTION report_anchor(p_module uuid, p_machine uuid, p_id uuid, p_state anchor_state, p_path text, p_candidate text)
RETURNS void LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE v_project uuid; v_old code_anchors;
BEGIN
  SELECT project_id INTO v_project FROM project_modules WHERE id = p_module;
  PERFORM 1 FROM projects WHERE id = v_project FOR UPDATE;
  SELECT * INTO v_old FROM code_anchors WHERE id = p_id AND module_id = p_module FOR UPDATE;
  IF NOT FOUND THEN RETURN; END IF;
  IF EXISTS (SELECT 1 FROM code_anchors WHERE lineage_id = v_old.lineage_id AND module_id = p_module
              AND rel_path = p_path AND snippet = v_old.snippet AND id <> p_id) THEN
    DELETE FROM code_anchors WHERE id = p_id; -- o trecho foi parar onde outra âncora do mesmo item já aponta
  ELSE
    UPDATE code_anchors SET state = p_state, rel_path = p_path, checked_at = now(), machine_id = p_machine,
           candidate = CASE WHEN p_state = 'changed' THEN p_candidate END
     WHERE id = p_id;
  END IF;
  PERFORM refresh_needs_review(v_old.lineage_id, 'âncora');
  UPDATE projects SET index_epoch = index_epoch + 1 WHERE id = v_project;
END $$;

-- "Ainda vale": o trecho atual vira a referência. O que sumiu deixa de ser vigiado. O id novo faz cada máquina conferir de novo.
CREATE FUNCTION reanchor_item(p_item uuid, p_actor text) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE v_item memory_items;
BEGIN
  PERFORM 1 FROM projects WHERE id = (SELECT project_id FROM memory_items WHERE id = p_item) FOR UPDATE;
  SELECT * INTO v_item FROM memory_items WHERE id = p_item AND status = 'active' AND upper_inf(recorded_during);
  IF NOT FOUND THEN RAISE EXCEPTION 'item % não está ativo', p_item USING ERRCODE = '55000'; END IF;
  WITH gone AS (
    DELETE FROM code_anchors WHERE lineage_id = v_item.lineage_id AND state IN ('changed', 'missing') RETURNING *)
  INSERT INTO code_anchors (lineage_id, module_id, rel_path, symbol, snippet, machine_id, episode_id)
  SELECT lineage_id, module_id, rel_path, symbol, candidate, machine_id, episode_id FROM gone WHERE candidate IS NOT NULL
  ON CONFLICT DO NOTHING;
  IF NOT FOUND AND NOT v_item.needs_review THEN RAISE EXCEPTION 'item % não tem drift', p_item USING ERRCODE = '55000'; END IF;
  PERFORM refresh_needs_review(v_item.lineage_id, p_actor);
  UPDATE projects SET index_epoch = index_epoch + 1 WHERE id = v_item.project_id;
END $$;

-- Purge: apaga o texto do episódio e tudo o que só ele sustentava. A linha do episódio fica, vazia, para um reenvio da
-- máquina do agente ser reconhecido como repetido em vez de gravar o segredo de novo. Só o dono do banco executa.
CREATE FUNCTION purge_episode(p_episode uuid) RETURNS TABLE (ref integer, erased boolean)
LANGUAGE plpgsql SET search_path = public, pg_temp AS $$
#variable_conflict use_column
DECLARE v_project uuid; v_alone uuid[]; v_shared uuid[];
BEGIN
  SELECT project_id INTO v_project FROM episodes WHERE id = p_episode;
  IF NOT FOUND THEN RAISE EXCEPTION 'episódio % não existe', p_episode USING ERRCODE = 'P0002'; END IF;
  PERFORM 1 FROM projects WHERE id = v_project FOR UPDATE;
  SELECT coalesce(array_agg(l.lineage_id) FILTER (WHERE NOT l.other), '{}'), coalesce(array_agg(l.lineage_id) FILTER (WHERE l.other), '{}')
    INTO v_alone, v_shared
    FROM (SELECT DISTINCT v.lineage_id, EXISTS (SELECT 1 FROM item_evidence o
                 WHERE o.lineage_id = v.lineage_id AND o.episode_id <> p_episode) AS other
            FROM item_evidence v WHERE v.episode_id = p_episode) l;
  RETURN QUERY SELECT DISTINCT m.ref, m.lineage_id = ANY (v_alone) FROM memory_items m
                WHERE m.lineage_id = ANY (v_alone || v_shared) ORDER BY 1;

  DELETE FROM item_evidence WHERE episode_id = p_episode OR lineage_id = ANY (v_alone);
  DELETE FROM code_anchors WHERE episode_id = p_episode OR lineage_id = ANY (v_alone);
  DELETE FROM rule_checks WHERE lineage_id = ANY (v_alone);
  -- Quem perdeu a contradição ou a âncora precisa ter a dúvida recalculada depois de apagar.
  v_shared := v_shared || ARRAY(SELECT dst FROM memory_edges WHERE src = ANY (v_alone) AND kind = 'CONTRADICTS');
  DELETE FROM memory_edges WHERE src = ANY (v_alone) OR dst = ANY (v_alone);
  UPDATE memory_items SET supersedes = NULL WHERE supersedes = ANY (v_alone);
  DELETE FROM memory_items WHERE lineage_id = ANY (v_alone);
  PERFORM refresh_needs_review(x, 'purge') FROM unnest(v_shared) x;
  DELETE FROM topics t WHERE t.project_id = v_project
     AND NOT EXISTS (SELECT 1 FROM memory_items m WHERE m.topic_id = t.id OR m.similar_topic = t.id)
     AND NOT EXISTS (SELECT 1 FROM topics o WHERE o.merged_into = t.id);
  UPDATE episodes SET user_intent = '', assistant_final = '', diff = '', diff_stat = '{}', extraction_note = NULL,
         noise_reason = CASE WHEN state IN ('queued', 'failed') THEN 'purge' ELSE noise_reason END,
         state = CASE WHEN state IN ('queued', 'failed') THEN 'noise' ELSE state END, purged_at = now()
   WHERE id = p_episode;
  UPDATE projects SET index_epoch = index_epoch + 1 WHERE id = v_project;
END $$;

REVOKE EXECUTE ON FUNCTION refresh_needs_review(uuid, text), add_anchor(uuid, uuid, text, text, boolean),
  report_anchor(uuid, uuid, uuid, anchor_state, text, text), reanchor_item(uuid, text), purge_episode(uuid) FROM PUBLIC;
