-- O painel mostra de novo o código de uma conexão. Aqui fica só a versão cifrada, com uma chave derivada da review_key, que mora
-- fora do banco: quem ler uma cópia do banco não consegue usar os códigos. NULL = criado sem o painel, ou conexão encerrada.
ALTER TABLE api_tokens ADD COLUMN token_sealed bytea;
