import type { Agent, Connection, Kind } from "./api";

export const agentNames: Record<Agent | "human", string> = {
  claude_code: "Claude Code",
  codex: "Codex",
  antigravity: "Antigravity",
  human: "Pessoa",
};

/** O nome que o programa da linha de comando usa. */
export const agentCommands: Record<Agent, string> = { claude_code: "claude-code", codex: "codex", antigravity: "antigravity" };

export const kindNames: Record<Kind, string> = {
  BUSINESS_RULE: "Regra",
  ARCHITECTURE: "Arquitetura",
  FEATURE: "Funcionalidade",
  BUGFIX_LESSON: "Lição de erro",
};
export const kinds = Object.keys(kindNames) as Kind[];

export const sourceNames: Record<string, string> = {
  user_prompt: "seu pedido",
  code_diff: "código alterado",
  assistant_claim: "afirmação do agente",
  human_review: "revisão",
};

const number = new Intl.NumberFormat("pt-BR");
export const count = (n: number) => number.format(n);
export const plural = (n: number, one: string, many: string) => `${count(n)} ${n === 1 ? one : many}`;
export const dollars = (n: number) => `US$ ${n.toLocaleString("pt-BR", { minimumFractionDigits: 2, maximumFractionDigits: n < 0.1 ? 4 : 2 })}`;
export const megabytes = (bytes: number) => `${(bytes / 1_048_576).toLocaleString("pt-BR", { maximumFractionDigits: 1 })} MB`;

const dayFormat = new Intl.DateTimeFormat("pt-BR", { day: "numeric", month: "short", year: "numeric" });
const momentFormat = new Intl.DateTimeFormat("pt-BR", { day: "2-digit", month: "2-digit", year: "numeric", hour: "2-digit", minute: "2-digit" });
export const day = (iso: string) => dayFormat.format(new Date(iso)).replaceAll(" de ", " ").replace(".", "");
export const moment = (iso: string) => momentFormat.format(new Date(iso));

/** Data local em AAAA-MM-DD, o formato do campo de data. */
export function isoDay(iso: string): string {
  const d = new Date(iso);
  return `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, "0")}-${String(d.getDate()).padStart(2, "0")}`;
}

const relative = new Intl.RelativeTimeFormat("pt-BR", { numeric: "auto" });
export function ago(iso: string, now = Date.now()): string {
  const seconds = (Date.parse(iso) - now) / 1000;
  const size = Math.abs(seconds);
  if (size < 60) return "agora";
  if (size < 3600) return relative.format(Math.round(seconds / 60), "minute");
  if (size < 86_400) return relative.format(Math.round(seconds / 3600), "hour");
  if (size < 30 * 86_400) return relative.format(Math.round(seconds / 86_400), "day");
  return day(iso);
}

export type Presence = "live" | "used" | "waiting" | "expired" | "revoked";
const LIVE_MS = 5 * 60_000;

export function presence(c: Connection, now = Date.now()): Presence {
  if (c.state === "revogado") return "revoked";
  if (c.state === "vencido") return "expired";
  if (!c.last_used) return "waiting";
  return now - Date.parse(c.last_used) < LIVE_MS ? "live" : "used";
}

export function presenceText(c: Connection): string {
  switch (presence(c)) {
    case "live":
      return "Ativo agora";
    case "used":
      return `Usado ${ago(c.last_used ?? c.created_at)}`;
    case "waiting":
      return "Ainda não conectou";
    case "expired":
      return `Venceu em ${day(c.expires_at)}`;
    case "revoked":
      return "Encerrado";
  }
}

export const connectCommand = (agent: Agent, code?: string) =>
  `curl -fsSL ${location.origin}/ligar.sh | bash -s -- ${agentCommands[agent]}${code ? ` ${code}` : ""}`;
