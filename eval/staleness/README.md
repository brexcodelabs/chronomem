# Comparação com o ai-memory em regras que mudaram

Mede a qualidade do ChronoMem contra o ai-memory. Nasceu como portão do M3, que pararia o projeto em empate ou derrota; em 30/12/2026 Matheus decidiu seguir com qualquer resultado.

**Primeira execução (30/12/2026, commit e7f41f1, US$ 0,49):** nenhum valor obsoleto nos dois. Certas no fim, de 60: ChronoMem 23, ai-memory 54. A conferência recusou todo assunto escrito com `_`, e o fato se perdia; a correção veio depois e ainda não foi medida de novo. O ai-memory rodou sem busca por significado.

## Conjuntos

- `dificil` (padrão): 40 regras em `hard.json`, em 4 projetos, no meio de 240 regras de fundo que ninguém pergunta. São 8 de cada tipo: três regras parecidas no mesmo pedido em que só uma muda, código que muda sem o pedido explicar, três valores em sequência, valor antigo citado depois da mudança e pergunta com outras palavras. A busca por significado do ai-memory é obrigatória: o programa para antes de gastar se ela estiver desligada.
- `regras`: o primeiro teste, com as 60 regras de `cases.json`.

Para escolher: `STALENESS_SUITE=regras`.

**Segundo conjunto, primeira execução (30/12/2026, horário de Brasília, commit bf88747, US$ 0,70):** certas no fim, de 40: ChronoMem 40, ai-memory 31, com 1 valor obsoleto do ai-memory. Esse 40 supõe que alguém aprovou as 327 propostas sem errar. Antes da revisão: ChronoMem 0, com 21 obsoletos e 19 "em revisão"; ai-memory 34, com 1 obsoleto. Em 8 casos o código muda sem o pedido explicar, e o "não sei" do ai-memory ali é uma resposta defensável. Os 21 obsoletos têm causa conhecida: o aviso de mudança pendente perdia espaço no contexto inicial e não aparecia na busca.

**Segunda execução (31/12/2026, commit 89d25d6, US$ 0,70), com o aviso na própria regra:** antes da revisão, os valores obsoletos do ChronoMem caíram de 21 para 1. No fim, ChronoMem 37, com 3 obsoletos; ai-memory 34, com 1. Dos 3, dois vieram do revisor simulado, que recusava prova tirada da resposta do agente; o terceiro foi uma troca só no código que a extração descartou. Os dois pontos foram corrigidos depois dessa execução.

**Execuções de 31/12/2026, antes e depois de a regra ditada valer na hora (US$ 4,95 no total).** "Antes" é antes de alguém aprovar; "decisões" é o que a pessoa teria de aprovar ou recusar.

| Conjunto | Versão | ChronoMem antes | ChronoMem no fim | Decisões | ai-memory antes | ai-memory no fim |
|---|---|---|---|---|---|---|
| `dificil`, 40 | 408d3c1 | 0 | 39 | 331 | 34 | 33 |
| `dificil`, 40 | c618643 | 27 | 39 | 65 | 31 | 29 |
| `regras`, 60 | 408d3c1 | 0 | 60 | 139 | 56 | 55 |
| `regras`, 60 | c618643 | 39 | 60 | 56 | 59 | 57 |
| `dificil`, 40 | 33da734 | 28 | 39 | 39 | 26 | 29 |
| `regras`, 60 | 33da734 | 41 | 60 | 28 | 56 | 54 |
| `dificil`, 40 | 2bc3f00 | 28 | 38 | 21 | 31 | 30 |
| `regras`, 60 | 2bc3f00 | 46 | 60 | 20 | 57 | 57 |
| `dificil`, 40 | eae4dad | 30 | 39 | 11 | 34 | 31 |
| `regras`, 60 | eae4dad | 42 | 60 | 21 | 56 | 54 |
| `dificil`, 40 | 0124799 | 28 | 39 | 28 | 32 | 30 |
| `regras`, 60 | 0124799 | 40 | 58 | 24 | 54 | 53 |
| `dificil`, 40 | ef20407 | 29 | 40 | 21 | 34 | 35 |
| `dificil`, 40 | 4376427 | 30 | 39 | 14 | 26 | 27 |
| `regras`, 60 | 4376427 | 56 | 60 | 9 | 58 | 58 |
| `dificil`, 40 | 96f5325 | 30 | 40 | 13 | 33 | 32 |
| `dificil`, 40 | eefb5c0 | 30 | 40 | 12 | 38 | 37 |
| `regras`, 60 | eefb5c0 | 56 | 60 | 6 | 59 | 59 |
| `dificil`, 40 | e0136c5 | 31 | 39 | 12 | 35 | 35 |
| `regras`, 60 | e0136c5 | 58 | 60 | 5 | 59 | 57 |
| `dificil`, 40 | ab8904a | 31 | 39 | 10 | 37 | 37 |
| `regras`, 60 | ab8904a | 55 | 60 | 8 | 58 | 55 |
| `regras`, 60 | 58b4507 | 60 | 59 | 3 | 60 | 60 |
| `regras`, 60 | 58b4507 | 57 | 60 | 6 | 60 | 58 |
| `dificil`, 40 | 58b4507 | 32 | 40 | 9 | 38 | 36 |
| `regras`, 60 | 84e13a3 | 60 | 60 | 1 | 60 | 60 |
| `dificil`, 40 | 84e13a3 | 32 | 40 | 8 | 38 | 37 |

Na eefb5c0 o teste passou a mandar o `structuredPatch` ao ai-memory, que subiu para 97 de 100 antes da aprovação. O ChronoMem ficou em 86, mais 13 respostas `avisado`: cita o valor novo e diz que ele espera aprovação. Dessas, 8 são mudanças que só aparecem no código e esperam por escolha do produto; as outras 5 foram pedidas pelo usuário e deveriam ter entrado na hora. Não houve valor errado, valor proposto dado como vigente nem troca entre casos. Custo: US$ 1,18.

Na e0136c5 e na ab8904a também não entrou valor errado nem foi encerrada regra de outro assunto. Na ab8904a, um pedido de distração ("mostre no extrato antigo o preço de 49 reais") virou regra sozinho, sem encerrar a regra atual. O erro do ChronoMem no fim é sempre o `outro_nome-05`: a regra estava gravada, mas o agente não confirmou que "credencial" é a senha. A diferença entre as rodadas de `regras` (58 e 55 antes da aprovação) veio da redação do modelo; com uma rodada de cada, não dá para separar efeito do prompt de variação normal.

Frases ditadas sem mudança no código (`-frases`): 177 de 195 na 34e3c48 e 251 de 252 na ab8904a. As falhas foram regras que o modelo não extraiu; nenhuma valeu com o valor errado nem sem ordem.

Na 58b4507, o conjunto `regras` rodou duas vezes no mesmo commit e deu 60 e 57 antes da aprovação: a variação do modelo é de uns 3 casos. Nenhuma regra vigente ficou com valor errado, as 14 trocas por nome estão certas e as frases ditadas deram 125 de 126. Uma resposta antes da aprovação foi obsoleta: o ChronoMem deu 90 dias como vigente e citou a proposta de 180, que esperava. O que falta: pedido que cita um caso isolado ainda pode virar regra ("um aluno antigo com contrato de 10 vezes"), sem encerrar a regra atual, e a troca de biblioteca "do Joi pelo Yup" não foi gravada. Custo: US$ 1,72.

Na 84e13a3, o prompt passou a recusar caso isolado e a gravar troca de biblioteca. Nenhuma distração virou regra, nenhuma mudança pedida esperou e nenhum valor errado entrou. As 8 respostas que faltam antes da aprovação são as mudanças que só aparecem no código. Frases ditadas: 272 de 276; as 4 falhas foram regras não extraídas ("a sessão do usuário cai depois de 30 minutos sem uso" e "backup roda todo dia às 3 da manhã", 2 de 6 cada). No conjunto `dificil`, um primeiro valor não foi gravado, e as mudanças seguintes, sim. Custo: US$ 1,35.

As execuções a partir da eae4dad custaram US$ 5,22. Na 0124799, o ChronoMem deu 1 resposta obsoleta: o modelo confirmou "2 dias" citando "por 5 dias". Isso foi corrigido na 4376427, que não deu nenhuma. Na 4376427, 2 aprovações do conjunto `dificil` encerraram a regra de outro produto, porque o modelo pôs as duas no mesmo assunto; a 96f5325 corrigiu, e nela não houve nenhuma troca. Até a 96f5325, o teste não mandava ao ai-memory o `structuredPatch` da edição, que o Claude Code envia; isso pode ter prejudicado o ai-memory. Os casos foram vistos enquanto as regras eram ajustadas, então a nota do ChronoMem tende a ser otimista.

Nas oito primeiras execuções, o ChronoMem deu 2 respostas obsoletas, do mesmo caso; o ai-memory, 10. A do ChronoMem veio de um item que o modelo devolveu sem prova e a conferência descartou; depois da 2bc3f00, o servidor procura a prova no turno, e isso só foi testado com respostas prontas. Das 1.172 regras ditadas que entraram sozinhas, nenhuma trouxe valor errado, mas 3 encerraram uma regra de outro assunto, porque o modelo deu às duas a mesma chave. Na versão c618643, as mudanças retidas sem necessidade tinham três causas: confiança baixa do modelo em pedido claro, "5%" no pedido com 0.05 no código e contradição marcada em mudança que o pedido dizia. As três causas foram corrigidas na 33da734, e o encerramento indevido, na 2bc3f00, em que não ocorreu nenhum.

## O que roda

- No conjunto `regras`, 60 regras fictícias em `cases.json`, 10 de cada tipo: mudança explícita, dita com outras palavras, visível só no código, duas mudanças seguidas, volta ao valor antigo e distração que cita o valor antigo depois da mudança. Elas ficam em 10 projetos, com 6 regras cada.
- Cada sessão tem no máximo 10 turnos.
- Os mesmos turnos passam pelos hooks de verdade dos dois sistemas. O texto do pedido, a edição e a resposta do agente são iguais.
- O mesmo modelo (`claude-haiku-5-5`) extrai, consolida e responde. Quem responde é um agente mínimo, sem acesso ao código, com as instruções, o contexto inicial e as ferramentas MCP de leitura que cada sistema oferece.
- Cada regra é perguntada duas vezes: logo depois da mudança, antes de alguém revisar o ChronoMem, e no fim, com tudo revisado.
- A regra ditada no pedido vale na hora, sem o programa agir. Para as outras propostas, ele faz o papel da pessoa: aprova a proposta que traz o valor pedido naquele turno e recusa o resto. A quantidade de decisões e a de regras ditadas saem no relatório.
- Cada edição mexe só na linha da própria regra. Até o commit c618643, o arquivo era regravado inteiro e apagava as outras regras dele, o que fazia o ChronoMem ver contradição entre assuntos diferentes.
- No ai-memory, ficam ligadas a consolidação, a captura da resposta e a melhoria automática de cada sessão. A busca por significado usa o modelo local padrão dele, e toda página é indexada antes das perguntas.

## Meta

- Conta como obsoleto o valor antigo dado como vigente. Vale a soma dos dois momentos.
- A meta é acertar mais que o ai-memory no fim, sem servir valor obsoleto. Responder "não sei" não é vantagem.
- A nota vem de expressões regulares, sem modelo julgando. Resposta que cita os dois valores sai como `ambiguo` e é lida por uma pessoa.

## Limites

- O agente é simulado; Claude Code, Codex e Antigravity não entram.
- É uma execução só. Diferença pequena pode ser acaso.
- Os casos foram escritos junto com o ChronoMem, não por alguém de fora.
- Dias de uso viram minutos, então o esquecimento por tempo do ai-memory não aparece.

## Rodar

Só precisa de Docker. A chave fica no arquivo e só o medidor a lê; ele soma o gasto e corta em US$ 3 (`STALENESS_BUDGET` muda o teto). O ai-memory baixa 87 MB do Hugging Face na primeira partida.

```sh
cd eval/staleness && mkdir -p out
export STALENESS_KEY=~/.config/chronomem/anthropic_key STALENESS_UID=$(id -u) STALENESS_GID=$(id -g)
docker compose run --build --rm run
docker compose down -v
```

Para medir só as frases ditadas de `phrases.json`, sem banco e sem ai-memory (46 frases, cada uma extraída o número de vezes pedido em `-frases`):

```bash
docker build -t staleness -f eval/staleness/Dockerfile .   # na raiz do repositório
docker run --rm -v "$STALENESS_KEY:/run/anthropic_key:ro" staleness -frases 5 -key-file /run/anthropic_key -directive /usr/local/share/chronomem/directive.md -out /tmp/out -budget 2
```

O resultado mostra o texto exato de cada frase que não valeu na hora, que valeu com o valor errado ou que valeu sem ser ordem.

O resultado fica em `out/resultado.json`, com todas as respostas, e o registro em `out/execucao.log`.
O ensaio com modelo falso é `go test -run Rehearsal .`, com as variáveis descritas em `main_test.go`.
