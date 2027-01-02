import { Tooltip } from "@base-ui/react/tooltip";
import type { Item, Kind, Memory, PastItem } from "./api";
import { day, kindNames } from "./format";

const DAY = 86_400_000;
const MIN_SPAN = 7 * DAY;
const MAX_ROWS = 14;
const TICKS = 5;

interface Version {
  id: string;
  title: string;
  from: number;
  until: number | null;
  current: boolean;
}

interface Lifeline {
  key: string;
  kind: Kind;
  project: string;
  title: string;
  target: string;
  versions: Version[];
  latest: number;
}

const topicKey = (i: Item | PastItem) => `${i.project}/${i.module ?? ""}/${i.topic}`;

/** Uma linha por assunto: os valores antigos e o de hoje ficam em sequência. */
export function lifelines(memory: Memory): Lifeline[] {
  const rows = new Map<string, Lifeline>();
  const shared = new Set<string>();
  const add = (item: Item | PastItem, current: boolean, key: string) => {
    const version: Version = { id: item.id, title: item.title, from: Date.parse(item.valid_from), until: item.until ? Date.parse(item.until) : null, current };
    const row = rows.get(key);
    if (row) {
      row.versions.unshift(version);
      row.latest = Math.max(row.latest, version.from);
    } else {
      rows.set(key, { key, kind: item.kind, project: item.project, title: item.title, target: item.id, versions: [version], latest: version.from });
    }
  };
  for (const item of memory.current) {
    if (item.scheduled) continue;
    // Assunto com vários valores ao mesmo tempo: cada um ganha a própria linha.
    const key = topicKey(item);
    add(item, true, shared.has(key) ? item.id : key);
    shared.add(key);
  }
  for (const item of memory.past) if (shared.has(topicKey(item))) add(item, false, topicKey(item));
  for (const row of rows.values()) row.versions.sort((a, b) => a.from - b.from);
  return [...rows.values()].sort((a, b) => b.latest - a.latest);
}

export function Timeline({ memory, onOpen }: { memory: Memory; onOpen: (id: string) => void }) {
  const all = lifelines(memory);
  const rows = all.slice(0, MAX_ROWS);
  const now = Date.now();
  const start = Math.min(now - MIN_SPAN, ...rows.flatMap((r) => r.versions.map((v) => v.from)));
  const at = (time: number) => `${((Math.min(time, now) - start) / (now - start)) * 100}%`;
  const sameDayTicks = (now - start) / TICKS < DAY;

  return (
    <div className="timeline">
      <p className="legend">
        <i className="swatch past" />
        valor anterior
      </p>
      <div className="lifelines">
        <div className="axis" aria-hidden="true">
          {Array.from({ length: sameDayTicks ? 2 : TICKS }, (_, i, steps = sameDayTicks ? 2 : TICKS) => (
            <span key={i} style={{ left: `${(i / steps) * 100}%` }}>
              {day(new Date(start + ((now - start) * i) / steps).toISOString()).replace(/ \d{4}$/, "")}
            </span>
          ))}
          <span className="now">agora</span>
        </div>
        <Tooltip.Provider delay={80}>
          <ol>
            {rows.map((row) => (
              <li key={row.key}>
                <Tooltip.Root>
                  <Tooltip.Trigger
                    className="lifeline"
                    data-kind={row.kind}
                    onClick={() => onOpen(row.target)}
                    aria-label={`${row.title}. ${kindNames[row.kind]} do projeto ${row.project}, ${row.versions.length > 1 ? `${row.versions.length} valores desde` : "vale desde"} ${day(new Date(row.versions[0]!.from).toISOString())}`}
                  >
                    <span className="lifeline-title">{row.title}</span>
                    <span className="track">
                      {row.versions.map((v) => (
                        <i key={`${v.id}${v.from}`} className="span" data-current={v.current || undefined} style={{ left: `min(${at(v.from)}, 100% - 0.5rem)`, right: `calc(100% - ${at(v.until ?? now)})` }} />
                      ))}
                    </span>
                  </Tooltip.Trigger>
                  <Tooltip.Portal>
                    <Tooltip.Positioner sideOffset={6}>
                      <Tooltip.Popup className="tooltip">
                        <b>{row.project}</b>
                        {row.versions.map((v) => (
                          <span key={`${v.id}${v.from}`}>
                            {day(new Date(v.from).toISOString())} · {v.title}
                          </span>
                        ))}
                      </Tooltip.Popup>
                    </Tooltip.Positioner>
                  </Tooltip.Portal>
                </Tooltip.Root>
              </li>
            ))}
          </ol>
        </Tooltip.Provider>
      </div>
      {all.length > rows.length && <p className="note">As {rows.length} mudanças mais recentes. As outras {all.length - rows.length} estão em Memória.</p>}
    </div>
  );
}
