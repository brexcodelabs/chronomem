#!/usr/bin/env bash
# Prova mensal: restaura a última cópia em um Postgres descartável e confere os invariantes.
set -euo pipefail
name=chronomem-restore-test
trap 'docker rm -fv "$name" >/dev/null 2>&1 || true' EXIT
docker run -d --name "$name" -e POSTGRES_HOST_AUTH_METHOD=trust pgvector/pgvector:pg18 >/dev/null
until docker exec "$name" pg_isready -h 127.0.0.1 -U postgres >/dev/null 2>&1; do sleep 1; done
restic dump --tag chronomem latest chronomem.dump | docker exec -i "$name" pg_restore -U postgres -d postgres --no-owner --exit-on-error
docker exec "$name" psql -U postgres -v ON_ERROR_STOP=1 -Atc \
  "SELECT 'itens ativos: ' || count(*) FROM memory_items WHERE status = 'active' AND upper_inf(recorded_during)"
