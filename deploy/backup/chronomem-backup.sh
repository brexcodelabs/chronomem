#!/usr/bin/env bash
# Cópia diária cifrada. RESTIC_REPOSITORY, RESTIC_PASSWORD_FILE e credenciais do bucket vêm de /etc/chronomem/backup.env
# Em outro Compose, CHRONOMEM_DB_SERVICE diz o nome do serviço do banco (padrão: db).
set -euo pipefail
cd "$(dirname "$(readlink -f "$0")")/.."
restic backup --stdin-filename chronomem.dump --tag chronomem \
  --stdin-from-command -- docker compose exec -T "${CHRONOMEM_DB_SERVICE:-db}" pg_dump -U chronomem -d chronomem -Fc
restic forget --tag chronomem --keep-daily 7 --keep-weekly 4 --keep-monthly 6 --prune
