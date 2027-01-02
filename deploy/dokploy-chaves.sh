#!/usr/bin/env bash
# Liga a extração e o painel de revisão na VPS com Dokploy. Rode como root, no terminal da VPS.
# Nenhum segredo passa por argumento de comando: a chave é lida sem aparecer na tela e tudo vai por entrada padrão.
set -euo pipefail
umask 077

SERVICE=com.docker.compose.service
app=$(docker ps -q --filter "label=$SERVICE=chronomem-app")
db=$(docker ps -q --filter "label=$SERVICE=chronomem-db")
if [ "$(wc -w <<<"$app")" != 1 ] || [ "$(wc -w <<<"$db")" != 1 ]; then
  echo "Não achei um chronomem-app e um chronomem-db rodando. Confira no Dokploy." >&2
  exit 1
fi
image=$(docker inspect -f '{{.Config.Image}}' "$app")
tools=$(docker inspect -f '{{.Config.Image}}' "$db")
volume=$(docker inspect -f '{{range .Mounts}}{{if eq .Destination "/run/app"}}{{.Name}}{{end}}{{end}}' "$app")
[ -n "$volume" ] || { echo "O chronomem-app não tem o volume /run/app." >&2; exit 1; }

in_volume() { docker run --rm -i --network none --user 0:0 --entrypoint bash -v "$volume:/app" "$tools" -euc "$1"; }
# A troca é por mv: uma falha no meio nunca deixa um arquivo pela metade.
save() { in_volume "umask 077; cat > /app/$1.new; [ -s /app/$1.new ]; chown 65532:65532 /app/$1.new; chmod 0400 /app/$1.new"; }
publish() { in_volume "mv /app/$1.new /app/$1" </dev/null; }
exists() { in_volume "[ -s /app/$1 ]" </dev/null; }

echo "Os turnos capturados, inclusive os que já estão na fila, passam a ir para a API do Claude."
read -rsp "Cole a chave da API do Claude (não aparece; Enter mantém a atual): " key </dev/tty
echo
if [ -n "$key" ]; then
  printf '%s' "$key" | save anthropic_key
  unset key
  echo "Testando a chave com um exemplo fictício..."
  if ! docker run --rm --read-only --cap-drop ALL -v "$volume:/run/app:ro" \
    -e CHRONOMEM_ANTHROPIC_KEY_FILE=/run/app/anthropic_key.new "$image" doctor; then
    in_volume 'rm -f /app/anthropic_key.new' </dev/null
    echo "A chave não passou no teste. Nada foi alterado." >&2
    exit 1
  fi
  publish anthropic_key
fi

answer=s
if exists review_key; then
  read -rp "O painel já tem senha. Criar outra e invalidar a atual? [s/N] " answer </dev/tty
fi
if [[ $answer == [sS] ]]; then
  password=$(od -An -N12 -tx1 /dev/urandom | tr -d ' \n' | sed 's/..../&-/g; s/-$//')
  notes=$(mktemp)
  trap 'rm -f "$notes"' EXIT
  printf '%s\n' "$password" | docker run --rm -i --network none "$image" review-key --account painel 2>"$notes" | save review_key
  publish review_key
  uri=$(grep -o 'otpauth://.*' "$notes")
  public=$(docker inspect -f '{{range .Config.Env}}{{println .}}{{end}}' "$app" | sed -n 's/^CHRONOMEM_PUBLIC_URL=//p')
  file="$HOME/chronomem-painel.txt"
  printf 'Painel: %s/painel/\nSenha: %s\nChave do aplicativo de códigos (tipo: baseada em tempo): %s\n' \
    "$public" "$password" "$(sed 's/.*[?&]secret=\([A-Z2-7]*\).*/\1/' <<<"$uri")" >"$file"
  chmod 600 "$file"
  echo
  cat "$file"
  echo
  echo "Guardei isto em $file, que só o root lê. Não cole em chat."
fi

docker restart "$app" >/dev/null
echo "Servidor reiniciado. Últimas linhas do log:"
sleep 5
docker logs --since 10s "$app" 2>&1 | tail -n 5
