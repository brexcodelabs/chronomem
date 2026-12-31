-- Sessões do painel, para sobreviverem a uma atualização do servidor.
-- token_mac depende da review_key, que fica fora do banco: ler ou gravar aqui não dá acesso, e trocar a chave encerra todas.
CREATE TABLE review_sessions (
  token_mac  bytea PRIMARY KEY CHECK (octet_length(token_mac) = 32),
  created_at timestamptz NOT NULL DEFAULT now(),
  expires_at timestamptz NOT NULL
);
