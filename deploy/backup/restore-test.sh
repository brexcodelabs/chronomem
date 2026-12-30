#!/usr/bin/env bash
# Prova mensal: restaura a última cópia em um Postgres descartável e confere se os dados chegaram.
set -euo pipefail
name=chronomem-restore-test-$$
image=pgvector/pgvector:pg18@sha256:63e9cea029fb69c2afb405eadc3e39e40d0619028d7745d203c04fd3352d3f2d
trap 'docker rm -fv "$name" >/dev/null 2>&1 || true' EXIT
docker run -d --name "$name" --network none -e POSTGRES_HOST_AUTH_METHOD=trust "$image" >/dev/null
for _ in $(seq 60); do
  if docker exec "$name" pg_isready -h 127.0.0.1 -U postgres >/dev/null 2>&1; then break; fi
  sleep 1
done
# Sem --no-acl a restauração pararia: o papel chronomem_app não faz parte da cópia. Ele volta com o comando migrate.
restic dump --tag chronomem latest /chronomem.dump |
  docker exec -i "$name" pg_restore -U postgres -d postgres --no-owner --no-acl --exit-on-error
docker exec "$name" psql -U postgres -v ON_ERROR_STOP=1 -At -c \
  "SELECT 'migrações: ' || count(*) FROM schema_migrations" -c \
  "SELECT 'projetos: ' || count(*) FROM projects" -c \
  "SELECT 'itens ativos: ' || count(*) FROM memory_items WHERE status = 'active' AND upper_inf(recorded_during)" -c \
  "SELECT 1 / (count(*) > 0)::int FROM schema_migrations"
