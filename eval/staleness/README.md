# Comparação com o ai-memory em regras que mudaram

É o portão do M3: se o ChronoMem não servir menos valores obsoletos que o ai-memory, o projeto para.

## O que roda

- 60 regras fictícias em `cases.json`, 10 de cada tipo: mudança explícita, dita com outras palavras, visível só no código, duas mudanças seguidas, volta ao valor antigo e distração que cita o valor antigo depois da mudança. Elas ficam em 10 projetos, com 6 regras cada.
- Os mesmos turnos passam pelos hooks de verdade dos dois sistemas. O texto do pedido, a edição e a resposta do agente são iguais.
- O mesmo modelo (`claude-haiku-5-5`) extrai, consolida e responde. Quem responde é um agente mínimo, sem acesso ao código, com as instruções, o contexto inicial e as ferramentas MCP de leitura que cada sistema oferece.
- Cada regra é perguntada duas vezes: logo depois da mudança, antes de alguém revisar o ChronoMem, e no fim, com tudo revisado.
- No ChronoMem, o programa faz o papel da pessoa: aprova a proposta que traz o valor pedido naquele turno e recusa o resto. A quantidade de decisões sai no relatório.
- No ai-memory, ficam ligadas a consolidação, a captura da resposta e a melhoria automática de cada sessão. A busca por significado fica no padrão dele.

## Regra de decisão, fixada antes da execução

- Conta como obsoleto o valor antigo dado como vigente. Vale a soma dos dois momentos.
- **Segue:** o ChronoMem tem menos obsoletos. **Para:** empate ou derrota.
- As respostas certas saem ao lado. Se o ChronoMem ganhar em obsoletos, mas acertar menos no fim, a decisão volta para Matheus: responder "não sei" não é vantagem.
- A nota vem de expressões regulares, sem modelo julgando. Resposta que cita os dois valores sai como `ambiguo` e é lida por uma pessoa.

## Limites

- O agente é simulado; Claude Code, Codex e Antigravity não entram.
- É uma execução só. Diferença pequena pode ser acaso.
- Os casos foram escritos junto com o ChronoMem, não por alguém de fora.
- Dias de uso viram minutos, então o esquecimento por tempo do ai-memory não aparece.

## Rodar

Só precisa de Docker. A chave fica no arquivo e só o medidor a lê; ele soma o gasto e corta em US$ 3.

```sh
cd eval/staleness && mkdir -p out
export STALENESS_KEY=~/.config/chronomem/anthropic_key STALENESS_UID=$(id -u) STALENESS_GID=$(id -g)
docker compose run --build --rm run
docker compose down -v
```

O resultado fica em `out/resultado.json`, com todas as respostas, e o registro em `out/execucao.log`.
O ensaio com modelo falso é `go test -run Rehearsal .`, com as variáveis descritas em `main_test.go`.
