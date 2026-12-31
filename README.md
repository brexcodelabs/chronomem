# ChronoMem

Memória temporal e governança por regras para Claude Code, Codex CLI e Antigravity CLI.

**Estado: M4 pronto para revisão.** Captura, extração, painel de aprovação e drift funcionam com dados fictícios. A [comparação com o ai-memory](eval/staleness/README.md) mede a qualidade.

| Pasta | Conteúdo |
|---|---|
| `cmd/chronomem` | Um binário para o servidor e para a máquina dos agentes |
| `internal/server`, `store` | Servidor MCP, tokens, identidade de projeto e consultas |
| `internal/worker`, `review` | Extração dos turnos e painel de aprovação |
| `internal/client`, `project` | Credenciais, ligação de pastas e âncora |
| `internal/hook`, `snapshot`, `spool` | Captura dos turnos, diff sem Git e fila de reenvio |
| `internal/scrub`, `noise`, `anchor` | Segredos, ruído e drift |
| `internal/purge` | Apagar um episódio que não devia ter sido gravado |
| `db/migrations` | Esquema bi-temporal, busca híbrida e funções de aprovação |
| `extractor` | Prompt, schema estrito e conferência da resposta do modelo |
| `mcp/tools.json` | Contrato das 6 tools, embutido no servidor |
| `clients`, `deploy` | Configurações dos agentes e [instalação na VPS](deploy/README.md) |

## Desenvolver

Exige Go 1.27 e Docker. Sem `CHRONOMEM_TEST_DATABASE_URL`, os testes do servidor são pulados e o resultado não vale.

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
