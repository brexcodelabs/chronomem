# ADR 001: Go para servidor e CLI

**Status:** aceito por Matheus em 30/12/2026.

**Decisão:** Go 1.27 e um único binário, `chronomem`, para servidor, hooks e revisão.

**Por quê:** o SDK MCP oficial cobre as duas gerações do protocolo, o binário compila sem cgo para Windows, macOS e Linux, e há fila transacional no próprio Postgres (River).

**Alternativas:** Rust exigiria escolher ou escrever a fila e um toolchain por alvo. TypeScript exigiria Node na máquina de cada hook.

**Consequência:** sem tree-sitter oficial em Go puro. O drift usa trechos de código, não símbolos, até a v1.0.

**Dependências aprovadas:** `modelcontextprotocol/go-sdk`, `jackc/pgx/v5`, `riverqueue/river`, `klauspost/compress` e, na VPS, `restic`. Cada uma entra no `go.mod` só no marco que a usa.
