#!/usr/bin/env bash
# Liga um agente ao ChronoMem na pasta atual. Rodar de novo não duplica nada.
# Uso: curl -fsSL __URL__/ligar.sh | bash -s -- <claude-code|codex|antigravity> [código]
# O servidor preenche __URL__, o sistema e a instrução dos agentes ao entregar este arquivo.
set -euo pipefail

fail() { echo "ERRO: $*" >&2; exit 1; }

# Configuração pessoal: não deve entrar no Git do projeto.
hide_from_git() {
  local exclude ignored
  exclude="$(git rev-parse --git-path info/exclude 2>/dev/null)" || return 0
  mkdir -p "$(dirname "$exclude")"
  for ignored in "$@"; do
    grep -qxF "$ignored" "$exclude" 2>/dev/null || echo "$ignored" >> "$exclude"
  done
}

connect_claude() {
  BIN="$bin" python3 - <<'PY'
import json, os, pathlib, shutil

path = pathlib.Path(".claude/settings.local.json")
settings = json.loads(path.read_text()) if path.exists() else {}
backup = path.with_name(path.name + ".antes-chronomem")
if path.exists() and not backup.exists():
    shutil.copy2(path, backup)
hooks = settings.setdefault("hooks", {})
events = {"SessionStart": ("session-start", 3), "UserPromptSubmit": ("prompt", 3), "Stop": ("turn-end", 10),
          "StopFailure": ("turn-cut", 10), "Interrupt": ("turn-cut", 10), "SubagentStart": ("subagent-start", 3),
          "PreCompact": ("flush", 5), "SessionEnd": ("flush", 5)}
for event, (action, timeout) in events.items():
    hook = {"type": "command", "command": os.environ["BIN"], "args": ["hook", "claude-code", action], "timeout": timeout}
    groups = hooks.setdefault(event, [])
    if not any(hook == h for g in groups for h in g.get("hooks", [])):
        groups.append({"hooks": [hook]})
path.parent.mkdir(exist_ok=True)
temp = path.with_name(path.name + ".tmp")
temp.write_text(json.dumps(settings, indent=2, ensure_ascii=False) + "\n")
temp.replace(path)
PY
  # Só o trecho entre as marcas é trocado.
  DIRECTIVE="$directive" python3 - <<'PY'
import os, pathlib, re

begin, end = "<!-- chronomem:inicio -->", "<!-- chronomem:fim -->"
path = pathlib.Path("CLAUDE.local.md")
text = path.read_text() if path.exists() else ""
block = f"{begin}\n{os.environ['DIRECTIVE']}\n{end}"
pattern = re.escape(begin) + ".*?" + re.escape(end)
if re.search(pattern, text, re.S):
    text = re.sub(pattern, lambda _: block, text, count=1, flags=re.S)
else:
    text = (text.rstrip() + "\n\n" if text.strip() else "") + block + "\n"
path.write_text(text)
PY
  hide_from_git '.claude/settings.local.json*' 'CLAUDE.local.md'
  claude mcp remove --scope local chronomem >/dev/null 2>&1 </dev/null || true
  claude mcp add-json --scope local chronomem \
    "{\"type\":\"http\",\"url\":\"$url/mcp\",\"headersHelper\":\"$bin auth-headers --agent claude-code\"}" </dev/null
  echo
  echo "Pronto. Abra o claude nesta pasta e rode /mcp para conferir."
}

connect_codex() {
  DIRECTIVE="$directive" BIN="$bin" URL="$url" python3 - <<'PY'
import json, os, pathlib, re, shlex, shutil, sys, tomllib

folder = pathlib.Path(".codex")
hooks_path, config_path = folder / "hooks.json", folder / "config.toml"
binary = os.environ["BIN"]
begin, end = "# chronomem:inicio", "# chronomem:fim"

settings = json.loads(hooks_path.read_text()) if hooks_path.exists() else {}
hooks = settings.setdefault("hooks", {})
events = {"SessionStart": ("session-start", 3), "UserPromptSubmit": ("prompt", 3), "Stop": ("turn-end", 10),
          "Interrupt": ("turn-cut", 3), "SubagentStart": ("subagent-start", 3), "SessionEnd": ("session-end", 3),
          "PreCompact": ("flush", 5)}
for event, (action, timeout) in events.items():
    hook = {"type": "command", "command": f"{shlex.quote(binary)} hook codex {action}", "timeout": timeout}
    groups = hooks.setdefault(event, [])
    if not any(hook == h for g in groups for h in g.get("hooks", [])):
        groups.append({"hooks": [hook]})

text = config_path.read_text() if config_path.exists() else ""
# Dois trechos: chave solta precisa vir antes da primeira tabela do TOML.
mine = re.escape(begin) + r".*?" + re.escape(end) + r"\n?"
rest = re.sub(mine, "", text, flags=re.S).strip("\n")
current = tomllib.loads(rest)
if "chronomem" in current.get("mcp_servers", {}):
    sys.exit("ERRO: .codex/config.toml já tem um servidor chronomem escrito à mão; tire-o e rode de novo")
if "developer_instructions" in current:
    sys.exit("ERRO: .codex/config.toml já tem developer_instructions; nada foi alterado")
q = lambda value: json.dumps(value, ensure_ascii=False)
top = f"{begin}\ndeveloper_instructions = {q(os.environ['DIRECTIVE'])}\n{end}\n"
server = f"""{begin}
[mcp_servers.chronomem]
url = {q(os.environ['URL'] + '/mcp')}
http_headers_helper = {q(shlex.quote(binary) + ' auth-headers --agent codex')}
startup_timeout_sec = 5
tool_timeout_sec = 15
required = false
enabled_tools = ["mem_index", "mem_search", "mem_timeline", "mem_get", "mem_evidence", "mem_record_episode"]
default_tools_approval_mode = "writes"
{end}
"""
new = top + (f"\n{rest}\n\n" if rest else "\n") + server
tomllib.loads(new)

folder.mkdir(exist_ok=True)
for path, content in ((hooks_path, json.dumps(settings, indent=2, ensure_ascii=False) + "\n"), (config_path, new)):
    backup = path.with_name(path.name + ".antes-chronomem")
    if path.exists() and not backup.exists() and binary not in path.read_text():
        shutil.copy2(path, backup)
    temp = path.with_name(path.name + ".tmp")
    temp.write_text(content)
    temp.replace(path)
PY
  hide_from_git '.codex/hooks.json*' '.codex/config.toml*'
  echo
  echo "Pronto. Abra o codex nesta pasta, confie na pasta e aprove os hooks em /hooks."
}

connect_antigravity() {
  DIRECTIVE="$directive" BIN="$bin" URL="$url" python3 - <<'PY'
import json, os, pathlib, shlex, shutil, subprocess, sys

binary = os.environ["BIN"]
# O código fica fora do projeto: o Antigravity só aceita o cabeçalho escrito no arquivo, e o do projeto pode ir para o Git.
hooks_path = pathlib.Path(".agents/hooks.json")
mcp_path = pathlib.Path.home() / ".gemini/config/mcp_config.json"
rule_path = pathlib.Path(".agents/rules/chronomem.md")

def load(path):
    text = path.read_text() if path.exists() else ""
    try:
        value = json.loads(text) if text.strip() else {}
    except ValueError as error:
        sys.exit(f"ERRO: {path} não é um JSON válido ({error}); nada foi alterado")
    if not isinstance(value, dict):
        sys.exit(f"ERRO: {path} não tem o formato esperado; nada foi alterado")
    return value

hooks, mcp = load(hooks_path), load(mcp_path)
servers = mcp.setdefault("mcpServers", {})
if not isinstance(servers, dict):
    sys.exit(f"ERRO: {mcp_path} não tem o formato esperado; nada foi alterado")
fresh = {hooks_path: "chronomem" not in hooks, mcp_path: "chronomem" not in servers}
events = {"SessionStart": ("session-start", 3), "PreInvocation": ("prompt", 3), "Stop": ("turn-end", 10)}
hooks["chronomem"] = {"enabled": True, **{
    event: [{"type": "command", "command": f"{shlex.quote(binary)} hook antigravity {action}", "timeout": timeout}]
    for event, (action, timeout) in events.items()}}
headers = json.loads(subprocess.run([binary, "auth-headers", "--agent", "antigravity"], check=True,
                                    capture_output=True, text=True, stdin=subprocess.DEVNULL).stdout)
servers["chronomem"] = {
    "serverUrl": os.environ["URL"] + "/mcp", "headers": headers, "timeoutSeconds": 15,
    "enabledTools": ["mem_index", "mem_search", "mem_timeline", "mem_get", "mem_evidence", "mem_record_episode"]}

def save(path, content, private=False):
    path.parent.mkdir(parents=True, exist_ok=True)
    target = path.resolve()  # quem guarda a configuração em outro lugar usa link simbólico
    backup = path.with_name(path.name + ".antes-chronomem")
    if path.exists() and fresh.get(path) and not backup.exists():
        shutil.copy2(path, backup)
    temp = target.with_name(target.name + ".tmp")
    temp.unlink(missing_ok=True)
    with open(os.open(temp, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600 if private else 0o644), "w") as out:
        out.write(content)
    temp.replace(target)

pretty = lambda value: json.dumps(value, indent=2, ensure_ascii=False) + "\n"
save(mcp_path, pretty(mcp), private=True)
save(rule_path, f"---\ntrigger: always_on\n---\n\n{os.environ['DIRECTIVE']}\n")
save(hooks_path, pretty(hooks))
PY
  hide_from_git '.agents/hooks.json*' '.agents/rules/chronomem.md'
  echo
  echo "Pronto. Abra o agy nesta pasta e rode /hooks para conferir. Se ele perguntar, confie na pasta."
}

# Tudo dentro de uma função: um download cortado no meio não executa nada.
main() {
  local agent="${1:-}" code="${2:-}" command="" temp
  url="__URL__"
  bin="$HOME/.local/bin/chronomem"
  case "$agent" in
    claude-code) command=claude ;;
    codex) command=codex ;;
    antigravity) command=agy; PATH="$PATH:$HOME/.local/bin" ;; # o instalador dele nem sempre ajusta o PATH
    *) fail "diga o agente: claude-code, codex ou antigravity" ;;
  esac
  [ "$(uname -sm)" = "__SISTEMA__" ] || fail "este instalador só atende __SISTEMA__ por enquanto; aqui é $(uname -sm)"
  [ "$PWD" != "$HOME" ] || fail "entre na pasta de um projeto antes de rodar"
  command -v python3 >/dev/null || fail "não achei o python3"
  [ -z "$command" ] || command -v "$command" >/dev/null || fail "não achei o comando $command; instale o agente antes"

  if [ -n "$code" ] || [ ! -x "$bin" ]; then
    echo "Baixando o programa do ChronoMem..."
    mkdir -p "$(dirname "$bin")"
    temp="$(mktemp "$bin.XXXXXX")"
    # Troca atômica: um agente aberto continua usando o programa antigo até terminar.
    curl -fsSL --retry 2 "$url/ligar/chronomem" -o "$temp" || { rm -f "$temp"; fail "o download falhou"; }
    chmod 755 "$temp"
    mv -f "$temp" "$bin"
  fi
  if [ -n "$code" ]; then
    printf '%s\n' "$code" | "$bin" login --url "$url" --agent "$agent" | tail -n +2
  elif ! "$bin" auth-headers --agent "$agent" >/dev/null 2>&1 </dev/null; then
    fail "este computador ainda não tem código para $agent; gere um no painel, em Conexões"
  fi
  "$bin" link </dev/null

  directive="$(cat <<'FIM_DIRETIVA'
__DIRETIVA__
FIM_DIRETIVA
)"
  case "$agent" in
    claude-code) connect_claude ;;
    codex) connect_codex ;;
    antigravity) connect_antigravity ;;
  esac
}

main "$@"
