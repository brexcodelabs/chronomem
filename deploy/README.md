# Instalar na VPS

Três contêineres: Postgres, servidor e Cloudflare Tunnel. Nenhuma porta fica aberta. Folga recomendada: 4 GB de RAM.

## 1. Subir

```bash
git clone https://github.com/brexcodelabs/chronomem /opt/chronomem && cd /opt/chronomem/deploy
printf 'CHRONOMEM_VERSION=%s\nCHRONOMEM_PUBLIC_URL=https://mem.exemplo.com\n' "$(git rev-parse --short HEAD)" > .env

install -d -m 700 secrets
for s in db_password db_app_password; do openssl rand -hex 24 | tr -d '\n' > secrets/$s; done
nano secrets/tunnel_token            # token do túnel, do painel da Cloudflare

docker compose build app
read -rs SENHA && printf '%s\n' "$SENHA" | docker run -i --rm "chronomem:$(git rev-parse --short HEAD)" review-key > secrets/review_key; unset SENHA
chown -R 65532:65532 secrets && chmod 400 secrets/*

docker compose run --rm migrate
docker compose up -d
```

O `review-key` mostra um endereço `otpauth://`. Cadastre o `secret` dele no aplicativo de códigos do celular.

No painel da Cloudflare, aponte o hostname do túnel para `http://app:8080`.

A pasta `secrets/` não entra na cópia de segurança. Guarde os valores no seu gerenciador de senhas.

### Com Dokploy

Use `docker-compose.dokploy.yml` no lugar dos passos acima. O Traefik do painel recebe o domínio, sem túnel, e as senhas do banco são geradas na VPS na primeira subida.

1. Crie um serviço Compose (tipo Docker Compose) apontando para o repositório, com o caminho `./deploy/docker-compose.dokploy.yml`.
2. Em Environment, defina `CHRONOMEM_VERSION` (o commit publicado) e `CHRONOMEM_PUBLIC_URL`.
3. Em Domains, aponte o domínio para o serviço `chronomem-app`, porta 8080, com HTTPS.
4. Publique. A migração roda sozinha antes do servidor.
5. Para ligar a extração e o painel, rode `deploy/dokploy-chaves.sh` como root na VPS. Ele pede a chave da API do Claude sem mostrá-la, testa a chave, gera a senha do painel e grava tudo no volume `app-secret`. Rode de novo para trocar a chave ou a senha.

Nos outros passos deste guia, troque `app` por `chronomem-app`, `db` por `chronomem-db` e `migrate` por `chronomem-migrate`.

Para a cópia de segurança, use o backup do próprio Dokploy, no lugar do passo 5:

1. Em S3 Destinations, cadastre um bucket fora da VPS.
2. Na aba Backups do serviço, crie um backup PostgreSQL: serviço `chronomem-db`, banco `chronomem`, usuário `chronomem`. O horário do cron é UTC.
3. Rode uma vez e confira o arquivo no bucket.

Para testar a restauração sem tocar no banco real, crie um banco vazio no terminal do contêiner `chronomem-db`, escolha-o em Restore Backup, confira os dados e apague-o. A cópia não traz as permissões do papel `chronomem_app`: depois de uma restauração de verdade, publique de novo para o `chronomem-migrate` recriá-las.

## 2. Ligar uma máquina

No painel, abra **Conexões** e **Gerar código**: cada código vale para um agente em uma máquina. Na máquina, entre na pasta do projeto e cole o comando que o painel mostra:

```bash
curl -fsSL https://mem.exemplo.com/ligar.sh | bash -s -- claude-code CODIGO
```

Ele baixa o programa do próprio servidor, grava o código e liga a pasta: hooks, servidor MCP e instrução do agente. Atende Claude Code e Codex em Linux do mesmo tipo do servidor. Para outra pasta, rode o mesmo comando sem o código.

O painel mostra o código de novo quando você pedir. No banco ele fica cifrado com uma chave derivada da `review_key`: trocar a `review_key` não derruba as conexões, mas os códigos antigos deixam de aparecer.

### À mão

Sem o painel, crie o token na VPS. Ele aparece uma vez só:

```bash
docker compose exec app /chronomem token create --machine notebook --agent claude-code
```

Na máquina, cole o token quando o comando pedir. Depois ligue cada projeto:

```bash
chronomem login --url https://mem.exemplo.com --agent claude-code
cd ~/projetos/loja && chronomem link            # projeto novo, ou o que já tem este caminho ou remoto Git
cd ~/projetos/loja-web && chronomem link --project loja --module web
```

`chronomem link --anchor` também grava `.chronomem.json`, para outra máquina achar o projeto sem Git.
O primeiro `link` de uma pasta também tira a cópia inicial dela, usada para calcular o que mudou em cada turno.

No painel, **Conexões** gera um comando que faz tudo isto em Linux 64 bits para os três agentes. No Antigravity, ele grava os hooks e a instrução em `.agents/` da pasta e o servidor MCP, com o código, em `~/.gemini/config/mcp_config.json`, fora do projeto.

Para fazer à mão, junte as configurações de [`clients/`](../clients) às que você já tem, sem substituir o arquivo:

| Agente | Hooks | Servidor MCP |
|---|---|---|
| Claude Code | `~/.claude/settings.json` | rode `mcp.sh` |
| Codex | `~/.codex/hooks.json` | `~/.codex/config.toml` |
| Antigravity | `~/.gemini/config/hooks.json` | `~/.gemini/config/mcp_config.json` |

O Codex só roda um hook novo depois que você confia nele.

Atualize o programa `chronomem` antes de copiar os hooks novos: a versão antiga não conhece `turn-cut`, `subagent-start` e `session-end`.

| Momento | O que o hook faz |
|---|---|
| Início da sessão | entrega ao agente as regras, a memória atual e o que espera aprovação |
| Início de um subagente (Claude Code e Codex) | entrega as regras ao subagente |
| Pedido enviado | guarda o pedido e o estado da pasta |
| Fim do turno | monta o diff e envia |
| Turno interrompido (Claude Code e Codex) ou com erro da API (Claude Code) | envia o que já foi feito, sem esperar o próximo pedido |
| Antes de compactar e fim da sessão | envia o que ficou na fila |

### O que sai da máquina

A cada turno: o seu pedido, a resposta final e o diff, até o limite de tamanho. Segredos conhecidos são trocados por `[REDACTED]` antes do envio, e arquivos como `.env` nem são lidos.

Sem rede, o turno espera em `~/.local/state/chronomem` e sai sozinho no próximo turno. Os hooks nunca travam o agente: em caso de erro, ele segue e a falha vai para `hook.log`, na mesma pasta.

```bash
chronomem spool status    # na fila, enviados, recusados e o último erro
chronomem spool replay    # reenvia agora; repetir não duplica
```

## 3. Extrair e aprovar

Sem chave de um provedor de modelos, o servidor captura os turnos e a fila espera. Use um dos dois:

| Provedor | Variável | Retenção dos turnos |
|---|---|---|
| API do Claude (`claude-haiku-5-5`) | `CHRONOMEM_ANTHROPIC_KEY_FILE` | A do contrato da conta. O padrão é apagar em até 30 dias, com [exceções](https://privacy.claude.com/en/articles/7996866-how-long-do-you-store-my-organization-s-data) |
| OpenRouter | `CHRONOMEM_OPENROUTER_KEY_FILE` | Só endpoints `zdr`, sem retenção. O servidor confere antes de enviar e a cada 6 horas |

Com as duas variáveis preenchidas, o servidor não sobe. No Dokploy, `dokploy-chaves.sh` faz tudo. Para ligar o OpenRouter no `docker-compose.yml`:

1. Rode `chronomem doctor` com a chave e confirme `zdr` e extração nos dois modelos.
2. Grave a chave em `secrets/openrouter_key` e descomente as três linhas `openrouter_key` do `docker-compose.yml`.
3. `docker compose up -d`

Acima de US$ 0,50 em 24 horas, a extração para e avisa no painel.

As propostas ficam em `https://mem.exemplo.com/painel/`, em **Para decidir**, com senha e código do celular. A sessão dura 30 dias em cada navegador, mesmo com atualização do servidor. Criar outra `review_key` encerra todas.

| Proposta | O que acontece |
|---|---|
| Regra ou mudança que você digitou no pedido, com o valor escrito nele | Vale na hora; o painel mostra por 7 dias com o botão Desfazer |
| Regra de negócio deduzida do código ou da resposta do agente | Sempre espera você |
| Mudança em algo já gravado que o pedido não explica, ou que veio de texto colado | Sempre espera você |
| Afirmação do agente, sem prova no pedido ou no código | Sempre espera você |
| Fato técnico novo, com prova no código ou no pedido | Entra como "não revisado"; dá para retirar |

Proposta sem decisão expira em 14 dias.

Enquanto espera, a proposta com prova no pedido ou no código aparece para o agente em uma lista separada, com o valor, a origem e a data, e ele é instruído a dizer que ela não foi aprovada. A que não tem prova só aparece no painel. O pedido que a extração ainda não leu também pode ser achado na busca, marcado como não processado.

### Quando o código muda

Cada regra guarda até 3 trechos do código que a cumpre. No início da sessão, a máquina confere só os arquivos que mudaram:

| O que aconteceu | Resultado |
|---|---|
| Formatação, comentário em linha própria, arquivo ou pasta com outro nome | Nada a fazer; o caminho é atualizado sozinho |
| O trecho mudou ou sumiu | O agente recebe um aviso de `DRIFT`, e o painel mostra antes e agora |

No painel, **Ainda vale** passa a vigiar o código atual. Se o trecho sumiu, a regra continua, sem vigia. Mensagem de erro ou nome de variável alterado dentro do trecho também avisa.

Uma pasta de projeto sem Git que mudou de nome continua no mesmo projeto se 90% dos arquivos estiverem iguais. Senão, rode `chronomem link --project nome`.

## 4. Atualizar

```bash
git pull && sed -i "s/^CHRONOMEM_VERSION=.*/CHRONOMEM_VERSION=$(git rev-parse --short HEAD)/" .env
docker compose build app && docker compose run --rm migrate && docker compose up -d
```

## 5. Cópia de segurança

Instale o `restic` e crie `/etc/chronomem/backup.env`, modo 0600, com `RESTIC_REPOSITORY`, `RESTIC_PASSWORD_FILE` e as credenciais do bucket. O bucket precisa ficar fora da VPS.

```bash
set -a; . /etc/chronomem/backup.env; set +a
restic init
cp backup/chronomem-backup.{service,timer} /etc/systemd/system/
systemctl daemon-reload && systemctl enable --now chronomem-backup.timer
systemctl start chronomem-backup && ./backup/restore-test.sh
```

Rode `restore-test.sh` uma vez por mês. Ele restaura em um Postgres descartável e não toca no banco real.

## 6. Apagar um segredo que passou

O filtro não pega tudo. Digite o texto que vazou, ache o episódio e apague:

```bash
read -rs TEXTO && printf '%s\n' "$TEXTO" | docker compose run --rm -T migrate purge --find; unset TEXTO
docker compose run --rm migrate purge ID              # mostra o que sairia
docker compose run --rm migrate purge --confirm ID
```

Sai o texto do episódio e todo item que só ele sustentava, mesmo aprovado. O comando também diz quais cópias de segurança apagar. **Troque a credencial de qualquer forma.**

## 7. Restaurar de verdade

**Apaga o banco atual.** O papel do servidor não vem na cópia; o `migrate` o recria.

```bash
docker compose stop app
docker compose exec -T db dropdb -U chronomem --maintenance-db postgres --force chronomem
docker compose exec -T db createdb -U chronomem --maintenance-db postgres chronomem
restic dump --tag chronomem latest /chronomem.dump |
  docker compose exec -T db pg_restore -U chronomem -d chronomem --no-owner --no-acl --exit-on-error
docker compose run --rm migrate && docker compose up -d
```
