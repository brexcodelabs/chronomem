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

## 2. Ligar uma máquina

Na VPS, um token por máquina e agente. Ele aparece uma vez só:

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

Junte as configurações de [`clients/`](../clients) às que você já tem, sem substituir o arquivo:

| Agente | Hooks | Servidor MCP |
|---|---|---|
| Claude Code | `~/.claude/settings.json` | rode `mcp.sh` |
| Codex | `~/.codex/hooks.json` | `~/.codex/config.toml` |
| Antigravity | `~/.gemini/config/hooks.json` | `~/.gemini/config/mcp_config.json` |

O Codex só roda um hook novo depois que você confia nele.

### O que sai da máquina

A cada turno: o seu pedido, a resposta final e o diff, até o limite de tamanho. Segredos conhecidos são trocados por `[REDACTED]` antes do envio, e arquivos como `.env` nem são lidos.

Sem rede, o turno espera em `~/.local/state/chronomem` e sai sozinho no próximo turno. Os hooks nunca travam o agente: em caso de erro, ele segue e a falha vai para `hook.log`, na mesma pasta.

```bash
chronomem spool status    # na fila, enviados, recusados e o último erro
chronomem spool replay    # reenvia agora; repetir não duplica
```

## 3. Extrair e aprovar

Sem a chave do OpenRouter, o servidor captura os turnos e a fila espera. Para ligar a extração:

1. Rode `chronomem doctor` com a chave e confirme `zdr` e extração nos dois modelos.
2. Grave a chave em `secrets/openrouter_key` e descomente as três linhas `openrouter_key` do `docker-compose.yml`.
3. `docker compose up -d`

O servidor confere de novo o `zdr` antes de enviar e a cada 6 horas. Sem essa garantia, ou acima de US$ 0,50 em 24 horas, ele para e avisa no painel.

As propostas ficam em `https://mem.exemplo.com/review`, com senha e código do celular. A sessão dura 15 minutos.

| Proposta | O que acontece |
|---|---|
| Regra de negócio | Sempre espera você |
| Mudança em algo já gravado | Sempre espera você |
| Afirmação do agente, sem prova no pedido ou no código | Sempre espera você |
| Fato técnico novo, com prova no código ou no pedido | Entra como "não revisado"; dá para retirar |

Proposta sem decisão expira em 14 dias.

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

## 6. Restaurar de verdade

**Apaga o banco atual.** O papel do servidor não vem na cópia; o `migrate` o recria.

```bash
docker compose stop app
docker compose exec -T db dropdb -U chronomem --maintenance-db postgres --force chronomem
docker compose exec -T db createdb -U chronomem --maintenance-db postgres chronomem
restic dump --tag chronomem latest /chronomem.dump |
  docker compose exec -T db pg_restore -U chronomem -d chronomem --no-owner --no-acl --exit-on-error
docker compose run --rm migrate && docker compose up -d
```
