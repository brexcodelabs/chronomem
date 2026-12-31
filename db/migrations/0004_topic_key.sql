-- A primeira parte da chave também aceita hífen (vale-refeicao.valor). O modelo escreve assim, e a recusa perdia o fato inteiro.
ALTER TABLE topics DROP CONSTRAINT topics_key_check;
ALTER TABLE topics ADD CONSTRAINT topics_key_check CHECK (key ~ '^[a-z0-9][a-z0-9-]*(\.[a-z0-9][a-z0-9-]*){0,4}$');
