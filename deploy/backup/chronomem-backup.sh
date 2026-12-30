#!/usr/bin/env bash
# Cópia diária cifrada. RESTIC_REPOSITORY, RESTIC_PASSWORD_FILE e credenciais do bucket vêm de /etc/chronomem/backup.env
set -euo pipefail
cd "$(dirname "$(readlink -f "$0")")/.."
restic backup --stdin-filename chronomem.dump --tag chronomem \
  --stdin-from-command -- docker compose exec -T db pg_dump -U chronomem -d chronomem -Fc
restic forget --tag chronomem --keep-daily 7 --keep-weekly 4 --keep-monthly 6 --prune
