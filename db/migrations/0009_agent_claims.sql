-- O agente às vezes registra pelo MCP a regra que o usuário acabou de escrever, e o turno traz a mesma regra com prova melhor.
-- Fica só a do turno: a cópia do agente sai da revisão quando cita o mesmo pedido.
CREATE FUNCTION absorb_claims(p_item uuid, p_episode uuid) RETURNS integer
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE v_new memory_items; v_said text; v_id uuid; v_count integer := 0;
BEGIN
  PERFORM 1 FROM projects WHERE id = (SELECT project_id FROM memory_items WHERE id = p_item) FOR UPDATE;
  SELECT * INTO v_new FROM memory_items WHERE id = p_item AND status IN ('active', 'pending_approval') AND origin <> 'assistant_claim';
  IF NOT FOUND THEN RETURN 0; END IF;
  SELECT user_intent INTO v_said FROM episodes
   WHERE id = p_episode AND project_id = v_new.project_id AND NOT intent_pasted AND idempotency_key NOT LIKE 'mcp:%';
  IF NOT FOUND THEN RETURN 0; END IF;
  FOR v_id IN
    SELECT w.id FROM memory_items w
     WHERE w.project_id = v_new.project_id AND w.id <> v_new.id AND w.status = 'pending_approval' AND w.origin = 'assistant_claim'
       AND w.scope_key = v_new.scope_key AND ((v_new.single_value AND w.topic_id = v_new.topic_id) OR f_same_text(w.title) = f_same_text(v_new.title))
       AND EXISTS (SELECT 1 FROM item_evidence v WHERE v.lineage_id = w.lineage_id AND position(v.quote IN v_said) > 0)
       AND NOT EXISTS (SELECT 1 FROM item_evidence v JOIN episodes e ON e.id = v.episode_id
                        WHERE v.lineage_id = w.lineage_id AND e.idempotency_key NOT LIKE 'mcp:%')
     ORDER BY w.id
  LOOP
    PERFORM close_pending(v_id, 'sistema', 'expire', 'o turno trouxe a mesma regra');
    v_count := v_count + 1;
  END LOOP;
  RETURN v_count;
END $$;

REVOKE EXECUTE ON FUNCTION absorb_claims(uuid, uuid) FROM PUBLIC;
