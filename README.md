# ChronoMem

Memória temporal e governança por regras para Claude Code, Codex CLI e Antigravity CLI.

**Estado: M0 (base).** Ainda não há servidor MCP nem hooks. O que existe:

| Pasta | Conteúdo |
|---|---|
| `cmd/chronomem` | Comandos `migrate` e `doctor` |
| `db/migrations` | Esquema bi-temporal, busca híbrida e funções de aprovação |
| `extractor` | Prompt, schema estrito e conferência da resposta do modelo |
| `internal/scrub`, `noise`, `anchor` | Segredos, ruído e drift |
| `mcp`, `clients`, `deploy` | Especificação das tools, configurações dos agentes e compose, para M1 e M2 |

## Desenvolver

Exige Go 1.27 e Docker.

```bash
docker run -d --name chronomem-dev -e POSTGRES_PASSWORD=teste -p 127.0.0.1:55432:5432 pgvector/pgvector:pg18
export CHRONOMEM_TEST_DATABASE_URL=postgres://postgres:teste@127.0.0.1:55432/postgres
go test ./...
```

Cada teste de banco cria e apaga o próprio banco. Sem a variável, eles são pulados fora do CI.

## Conferir os modelos

A chave é lida de um arquivo fora do repositório e nunca é impressa. As chamadas usam só dados fictícios.

```bash
CHRONOMEM_ANTHROPIC_KEY_FILE=~/.config/chronomem/anthropic_key go run ./cmd/chronomem doctor
CHRONOMEM_OPENROUTER_KEY_FILE=~/.config/chronomem/openrouter_key go run ./cmd/chronomem doctor
```

- **API do Claude:** testa o prompt e o schema durante o desenvolvimento.
- **OpenRouter:** é o provedor do produto. Lista os endpoints ZDR e faz uma extração real por modelo. **Pendente, e obrigatório antes de enviar qualquer dado real.**
