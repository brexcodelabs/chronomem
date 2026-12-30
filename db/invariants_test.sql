-- Verificações do blueprint, executadas por internal/migrate/migrate_test.go. Cada SELECT devolve rótulo e booleano.
SET client_min_messages = warning;
CREATE TEMP TABLE r (k text PRIMARY KEY, v text);
INSERT INTO machines (label) VALUES ('desktop');
INSERT INTO projects (slug, display_name) VALUES ('financeiro', 'Financeiro');
INSERT INTO project_modules (project_id, name) SELECT id, unnest(ARRAY['api','web']) FROM projects;
-- Regra de jan: pendente, depois aprovada
SELECT 't1 regra nasce pendente', (propose_item(p.id,'cobranca.multa',NULL,'BUSINESS_RULE','Multa por atraso acima de R$ 100','Multa de 2% só quando valor > 100','definição inicial','user_prompt',0.9,'2026-01-10')).status = 'pending_approval' FROM projects p;
SELECT 't2 aprovação ativa', (approve_item(id,'matheus')).status='active' FROM memory_items WHERE ref=1;
-- Mudança em mar, aprovada hoje
SELECT 't3 mudança nasce pendente', (propose_item(p.id,'cobranca.multa',NULL,'BUSINESS_RULE','Multa por atraso a partir de R$ 100','Multa de 2% quando valor >= 100','contrato novo','user_prompt',0.9,'2026-03-05')).status = 'pending_approval' FROM projects p;
SELECT 't4 antiga segue valendo enquanto pendente', count(*)=1 AND min(ref)=1 FROM mem_timeline((SELECT id FROM projects),'cobranca.multa');
INSERT INTO r SELECT 'antes', clock_timestamp()::text;
SELECT 't5 aprova', (approve_item(id,'matheus')).status='active' FROM memory_items WHERE ref=2;
SELECT 't6 fecha em mar, não hoje', array_agg(ref||':'||valid_from::date||'>'||coalesce(valid_until::date::text,'hoje')||':'||coalesce(superseded_by::text,'-') ORDER BY valid_from) = ARRAY['1:2026-01-10>2026-03-05:2','2:2026-03-05>hoje:-'] FROM mem_timeline((SELECT id FROM projects),'cobranca.multa');
SELECT 't7 viagem no tempo de registro', array_agg(ref)=ARRAY[1] AND bool_and(valid_until IS NULL) FROM mem_timeline((SELECT id FROM projects),'cobranca.multa',(SELECT v::timestamptz FROM r WHERE k='antes'));
-- Invariantes
DO $$ BEGIN
  INSERT INTO memory_items (lineage_id,project_id,ref,topic_id,kind,status,single_value,title,body,origin,confidence,valid_during)
  SELECT uuidv7(),project_id,99,topic_id,'BUSINESS_RULE','active',true,'furar','furar a fila','user_prompt',1,tstzrange('2020-01-01','2020-02-01') FROM memory_items LIMIT 1;
  RAISE EXCEPTION 'FALHA t8';
EXCEPTION WHEN check_violation THEN RAISE WARNING 't8 regra ativa sem humano: bloqueada'; END $$;
DO $$ BEGIN
  INSERT INTO memory_items (lineage_id,project_id,ref,topic_id,kind,status,single_value,title,body,origin,confidence,valid_during,approved_by)
  SELECT uuidv7(),project_id,99,topic_id,'BUSINESS_RULE','active',true,'dupla','verdade dupla','user_prompt',1,tstzrange('2026-04-01',NULL),'x' FROM memory_items LIMIT 1;
  RAISE EXCEPTION 'FALHA t9';
EXCEPTION WHEN exclusion_violation THEN RAISE WARNING 't9 duas verdades no mesmo tópico: bloqueada'; END $$;
SELECT 't10 decisão nova por diff ativa direto', (propose_item(p.id,'api.framework',m.id,'ARCHITECTURE','API usa Fastify','Servidor HTTP em Fastify 5','','code_diff',0.8,'2026-02-01')).status='active' FROM projects p JOIN project_modules m ON m.name='api';
SELECT 't11 alegação do assistente fica pendente', (propose_item(p.id,'api.cache',NULL,'ARCHITECTURE','Cache em memória','O cache fica em memória','','assistant_claim',0.8,'2026-02-01')).status='pending_approval' FROM projects p;
SELECT 't12 troca de arquitetura fica pendente', (propose_item(p.id,'api.framework',m.id,'ARCHITECTURE','API usa Hono','Servidor HTTP em Hono','','code_diff',0.8,'2026-05-01')).status='pending_approval' FROM projects p JOIN project_modules m ON m.name='api';
SELECT 't13 outro escopo não conflita', (propose_item(p.id,'api.framework',m.id,'ARCHITECTURE','Web usa Next','Front em Next','','code_diff',0.8,'2026-05-01')).status='active' FROM projects p JOIN project_modules m ON m.name='web';
-- Correção retroativa: vale desde antes da antiga
SELECT 't14 proposta retroativa', (propose_item(p.id,'cobranca.multa',NULL,'BUSINESS_RULE','Multa de 3%','Multa sempre foi de 3%','correção','user_prompt',0.9,'2026-01-01')).status='pending_approval' FROM projects p;
SELECT 't15 aprova', (approve_item(id,'matheus')).status='active' FROM memory_items WHERE title='Multa de 3%';
SELECT 't16 só a correção vale', count(*)=1 AND min(title)='Multa de 3%' FROM mem_timeline((SELECT id FROM projects),'cobranca.multa');
SELECT 't17 nada foi apagado', count(*)=2 FROM memory_items WHERE title LIKE 'Multa por atraso%' AND NOT upper_inf(recorded_during) AND upper_inf(valid_during);
-- Busca
SELECT 't18 acento e plural', (array_agg(title))[1]='Multa de 3%' FROM mem_search((SELECT id FROM projects),'qual a regra das multas?');
SELECT 't19 camelCase', count(*)>=1 FROM mem_search((SELECT id FROM projects),'calcMulta');
SELECT 't20 erro de digitação', count(*)>=1 FROM mem_search((SELECT id FROM projects),'fastfy');
SELECT 't21 obsoleto e pendente fora', count(*)=0 FROM mem_search((SELECT id FROM projects),'Hono contrato novo cache');
SELECT 't22 consulta vazia', count(*)=0 FROM mem_search((SELECT id FROM projects),'??');
DO $$ DECLARE i uuid; BEGIN SELECT id INTO i FROM memory_items WHERE title='API usa Hono';
 PERFORM close_pending(i,'sistema','expire'); BEGIN PERFORM approve_item(i,'x'); RAISE EXCEPTION 'FALHA t23'; EXCEPTION WHEN object_not_in_prerequisite_state THEN RAISE WARNING 't23 expirado não volta sem nova proposta'; END; END $$;
