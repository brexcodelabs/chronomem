import { useCallback, useEffect, useSyncExternalStore } from "react";

export type Agent = "claude_code" | "codex" | "antigravity";
export type Kind = "BUSINESS_RULE" | "ARCHITECTURE" | "FEATURE" | "BUGFIX_LESSON";

export interface Connection {
  id: string;
  machine: string;
  agent: Agent;
  state: "ativo" | "vencido" | "revogado";
  created_at: string;
  expires_at: string;
  last_used: string | null;
  viewable: boolean;
  projects: string[];
  turns: number;
}

export interface Code {
  id: string;
  code: string;
}

export interface Project {
  id: string;
  slug: string;
  name: string;
  created_at: string;
  folders: { machine: string; path: string; module: string }[];
  memories: number;
  pending: number;
  turns: number;
  last_turn: string | null;
  agents: Agent[];
}

export interface Item {
  id: string;
  ref: number;
  project: string;
  module: string | null;
  topic: string;
  kind: Kind;
  title: string;
  body: string;
  approved: boolean;
  needs_review: boolean;
  valid_from: string;
  drift: { path: string; was: string; now: string | null }[];
  recent: boolean;
  said: string | null;
  previous: string | null;
  scheduled: boolean;
  until: string | null;
  from_code: boolean;
}

export interface PastItem {
  id: string;
  ref: number;
  project: string;
  module: string | null;
  topic: string;
  kind: Kind;
  title: string;
  body: string;
  valid_from: string;
  until: string;
}

export interface Memory {
  current: Item[];
  past: PastItem[];
}

export interface Proposal {
  id: string;
  ref: number;
  project: string;
  module: string | null;
  topic: string;
  kind: Kind;
  title: string;
  body: string;
  reason: string | null;
  origin: string;
  valid_from: string;
  proposed_at: string;
  contradicts: boolean;
  similar_topic: string | null;
  replaces: { ref: number; title: string; body: string; valid_from: string; similar: boolean }[];
  quotes: { source: string; quote: string; agent: string }[];
}

export interface Decisions {
  proposals: Proposal[];
  drifted: Item[];
  recent: Item[];
}

export interface Overview {
  memories: number;
  pending: number;
  projects: number;
  turns: number;
  turns_week: number;
  database_bytes: number;
  recent_turns: {
    id: string;
    project: string;
    agent: Agent | "human";
    machine: string | null;
    occurred_at: string;
    said: string;
    state: "queued" | "noise" | "extracted" | "failed";
    learned: number;
  }[];
  queue: {
    queued: number;
    waiting: string | null;
    spent_day: number;
    failed: { id: string; project: string; agent: Agent; occurred_at: string; reason: string }[];
  };
  paused: string;
}

interface Resources {
  overview: Overview;
  connections: Connection[];
  projects: Project[];
  memory: Memory;
  decisions: Decisions;
}

const TIMEOUT_MS = 15_000;
const POLL_MS = 20_000;

export class ApiError extends Error {
  constructor(
    readonly status: number,
    message: string,
  ) {
    super(message);
  }
}

let onSignedOut = () => {};
export function whenSignedOut(run: () => void): void {
  onSignedOut = run;
}

async function call<T>(method: "GET" | "POST", route: string, body?: object): Promise<T> {
  let res: Response;
  try {
    res = await fetch(`/painel/api/${route}`, {
      method,
      signal: AbortSignal.timeout(TIMEOUT_MS),
      ...(method === "POST" && { headers: { "Content-Type": "application/json" }, body: JSON.stringify(body ?? {}) }),
    });
  } catch {
    throw new ApiError(0, "Sem resposta do servidor. Confira a conexão e tente de novo.");
  }
  if (res.status === 204) return undefined as T;
  const data: unknown = await res.json().catch(() => null);
  if (!res.ok) {
    if (res.status === 401 && route !== "login") onSignedOut();
    const message = data && typeof data === "object" && "error" in data ? String(data.error) : `O servidor respondeu ${res.status}.`;
    throw new ApiError(res.status, message);
  }
  return data as T;
}

export const get = <T>(route: string) => call<T>("GET", route);
export const post = <T = void>(route: string, body?: object) => call<T>("POST", route, body);

export const messageOf = (error: unknown) => (error instanceof Error ? error.message : "Algo deu errado.");

interface Entry {
  data?: unknown;
  error?: string;
}

// Cache pequeno: voltar a uma tela mostra o que já se sabia enquanto a leitura nova chega.
const cache = new Map<string, Entry>();
const loading = new Map<string, Promise<void>>();
const listeners = new Set<() => void>();
const empty: Entry = {};
let generation = 0;

function update(name: string, entry: Entry) {
  cache.set(name, entry);
  for (const notify of listeners) notify();
}

function load(name: string): Promise<void> {
  const running = loading.get(name);
  if (running) return running;
  const started = generation;
  const job = get(name)
    .then(
      (data) => started === generation && update(name, { data }),
      (error: unknown) => started === generation && update(name, { ...cache.get(name), error: messageOf(error) }),
    )
    .then(() => {
      if (loading.get(name) === job) loading.delete(name);
    });
  loading.set(name, job);
  return job;
}

/** Relê tudo o que já foi lido. Uma leitura que começou antes da mudança é descartada. */
export async function refresh(): Promise<void> {
  generation++;
  loading.clear();
  await Promise.all([...cache.keys()].map(load));
}

export function forget(): void {
  generation++;
  cache.clear();
  loading.clear();
}

export function useResource<K extends keyof Resources>(name: K, pollMs = POLL_MS): { data?: Resources[K]; error?: string; retry: () => void } {
  const entry = useSyncExternalStore(
    (notify) => {
      listeners.add(notify);
      return () => listeners.delete(notify);
    },
    () => cache.get(name) ?? empty,
  );
  const retry = useCallback(() => void load(name), [name]);
  useEffect(() => {
    retry();
    const timer = setInterval(() => document.visibilityState === "visible" && retry(), pollMs);
    document.addEventListener("visibilitychange", retry);
    return () => {
      clearInterval(timer);
      document.removeEventListener("visibilitychange", retry);
    };
  }, [retry, pollMs]);
  return { data: entry.data as Resources[K] | undefined, error: entry.error, retry };
}
