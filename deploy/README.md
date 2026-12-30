# Instalar na VPS

Três contêineres: Postgres, servidor e Cloudflare Tunnel. Nenhuma porta fica aberta. Folga recomendada: 4 GB de RAM.

## 1. Subir

```bash
git clone https://github.com/brexcodelabs/chronomem /opt/chronomem && cd /opt/chronomem/deploy
printf 'CHRONOMEM_VERSION=%s\nCHRONOMEM_PUBLIC_URL=https://mem.exemplo.com\n' "$(git rev-parse --short HEAD)" > .env

install -d -m 700 secrets
for s in db_password db_app_password; do openssl rand -hex 24 | tr -d '\n' > secrets/$s; done
nano secrets/tunnel_token            # token do túnel, do painel da Cloudflare
chown -R 65532:65532 secrets && chmod 400 secrets/*

docker compose build app
docker compose run --rm migrate
docker compose up -d
```

No painel da Cloudflare, aponte o hostname do túnel para `http://app:8080`.

A pasta `secrets/` não entra na cópia de segurança. Guarde os três valores no seu gerenciador de senhas.

### Com Dokploy

Use `docker-compose.dokploy.yml` no lugar dos passos acima. O Traefik do painel recebe o domínio, sem túnel, e as senhas do banco são geradas na VPS na primeira subida.

1. Crie um serviço Compose (tipo Docker Compose) apontando para o repositório, com o caminho `./deploy/docker-compose.dokploy.yml`.
2. Em Environment, defina `CHRONOMEM_VERSION` (o commit publicado) e `CHRONOMEM_PUBLIC_URL`.
3. Em Domains, aponte o domínio para o serviço `chronomem-app`, porta 8080, com HTTPS.
4. Publique. A migração roda sozinha antes do servidor.

Nos outros passos deste guia, troque `app` por `chronomem-app`, `db` por `chronomem-db` e `migrate` por `chronomem-migrate`. Os scripts de `backup/` ainda usam os nomes do Compose padrão.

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

## 3. Atualizar

```bash
git pull && sed -i "s/^CHRONOMEM_VERSION=.*/CHRONOMEM_VERSION=$(git rev-parse --short HEAD)/" .env
docker compose build app && docker compose run --rm migrate && docker compose up -d
```

## 4. Cópia de segurança

Instale o `restic` e crie `/etc/chronomem/backup.env`, modo 0600, com `RESTIC_REPOSITORY`, `RESTIC_PASSWORD_FILE` e as credenciais do bucket. O bucket precisa ficar fora da VPS.

```bash
set -a; . /etc/chronomem/backup.env; set +a
restic init
cp backup/chronomem-backup.{service,timer} /etc/systemd/system/
systemctl daemon-reload && systemctl enable --now chronomem-backup.timer
systemctl start chronomem-backup && ./backup/restore-test.sh
```

Rode `restore-test.sh` uma vez por mês. Ele restaura em um Postgres descartável e não toca no banco real.

## 5. Restaurar de verdade

**Apaga o banco atual.** O papel do servidor não vem na cópia; o `migrate` o recria.

```bash
docker compose stop app
docker compose exec -T db dropdb -U chronomem --maintenance-db postgres --force chronomem
docker compose exec -T db createdb -U chronomem --maintenance-db postgres chronomem
restic dump --tag chronomem latest /chronomem.dump |
  docker compose exec -T db pg_restore -U chronomem -d chronomem --no-owner --no-acl --exit-on-error
docker compose run --rm migrate && docker compose up -d
```
