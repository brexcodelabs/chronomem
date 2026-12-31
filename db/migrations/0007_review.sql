-- Uma confirmação vale para o valor de hoje, não para um que ainda vai começar.
CREATE OR REPLACE FUNCTION confirm_item(p_project uuid, p_ref integer, p_origin trust_origin) RETURNS uuid
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE v_lineage uuid;
BEGIN
  IF p_origin = 'assistant_claim' THEN RETURN NULL; END IF;
  PERFORM 1 FROM projects WHERE id = p_project FOR UPDATE;
  UPDATE memory_items SET confirmations = confirmations + 1, last_confirmed = now()
   WHERE project_id = p_project AND ref = p_ref AND status = 'active'
     AND upper_inf(recorded_during) AND valid_during @> now()
  RETURNING lineage_id INTO v_lineage;
  RETURN v_lineage;
END $$;

-- A limpeza só tira os assuntos do que foi apagado. Antes ela levava também os apelidos, que não têm item próprio.
CREATE OR REPLACE FUNCTION purge_episode(p_episode uuid) RETURNS TABLE (ref integer, erased boolean)
LANGUAGE plpgsql SET search_path = public, pg_temp AS $$
#variable_conflict use_column
DECLARE v_project uuid; v_alone uuid[]; v_shared uuid[]; v_topics uuid[];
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

  SELECT coalesce(array_agg(DISTINCT x), '{}') INTO v_topics
    FROM memory_items m, unnest(ARRAY[m.topic_id, m.similar_topic]) x WHERE m.lineage_id = ANY (v_alone) AND x IS NOT NULL;
  DELETE FROM item_evidence WHERE episode_id = p_episode OR lineage_id = ANY (v_alone);
  DELETE FROM code_anchors WHERE episode_id = p_episode OR lineage_id = ANY (v_alone);
  DELETE FROM rule_checks WHERE lineage_id = ANY (v_alone);
  -- Quem perdeu a contradição ou a âncora precisa ter a dúvida recalculada depois de apagar.
  v_shared := v_shared || ARRAY(SELECT dst FROM memory_edges WHERE src = ANY (v_alone) AND kind = 'CONTRADICTS');
  DELETE FROM memory_edges WHERE src = ANY (v_alone) OR dst = ANY (v_alone);
  UPDATE memory_items SET supersedes = NULL WHERE supersedes = ANY (v_alone);
  DELETE FROM memory_items WHERE lineage_id = ANY (v_alone);
  PERFORM refresh_needs_review(x, 'purge') FROM unnest(v_shared) x;
  DELETE FROM topics t WHERE t.id = ANY (v_topics) AND t.merged_into IS NULL
     AND NOT EXISTS (SELECT 1 FROM memory_items m WHERE m.topic_id = t.id OR m.similar_topic = t.id)
     AND NOT EXISTS (SELECT 1 FROM topics o WHERE o.merged_into = t.id);
  UPDATE episodes SET user_intent = '', assistant_final = '', diff = '', diff_stat = '{}', extraction_note = NULL,
         noise_reason = CASE WHEN state IN ('queued', 'failed') THEN 'purge' ELSE noise_reason END,
         state = CASE WHEN state IN ('queued', 'failed') THEN 'noise' ELSE state END, purged_at = now()
   WHERE id = p_episode;
  UPDATE projects SET index_epoch = index_epoch + 1 WHERE id = v_project;
END $$;
