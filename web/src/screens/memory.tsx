import { Select } from "@base-ui/react/select";
import { Toggle } from "@base-ui/react/toggle";
import { ToggleGroup } from "@base-ui/react/toggle-group";
import { useDeferredValue, useState } from "react";
import { type Item, type Kind, type Memory, post, useResource } from "../api";
import { ago, count, day, kindNames, kinds, plural } from "../format";
import { go, useRoute } from "../router";
import { Confirm, Empty, Icon, KindTag, Loaded, Page, Sheet, useAction } from "../ui";

const plain = (text: string) => text.normalize("NFD").replace(/\p{M}/gu, "").toLowerCase();

export function MemoryScreen() {
  const memory = useResource("memory");
  const { query } = useRoute();
  const project = query.get("projeto") ?? "";
  const [text, setText] = useState("");
  const [chosen, setChosen] = useState<Kind[]>([]);
  const words = plain(useDeferredValue(text)).split(/\s+/).filter(Boolean);

  const open = (changes: Record<string, string>) => {
    const next = new URLSearchParams(query);
    for (const [key, value] of Object.entries(changes)) value ? next.set(key, value) : next.delete(key);
    go(`memoria${next.size ? `?${next}` : ""}`, true);
  };

  return (
    <Page title="Memória" lead="O que os agentes recebem como verdade hoje.">
      <Loaded from={memory}>
        {(m) => {
          const projects = [...new Set(m.current.map((i) => i.project))].sort();
          const found = m.current.filter((i) => {
            const all = plain(`${i.title} ${i.body} ${i.topic} ${i.project}`);
            return (!project || i.project === project) && (chosen.length === 0 || chosen.includes(i.kind)) && words.every((w) => all.includes(w));
          });
          const selected = m.current.find((i) => i.id === query.get("item"));
          return (
            <>
              <div className="filters" role="search">
                <div className="search">
                  <Icon name="search" />
                  <input className="input" type="search" aria-label="Buscar na memória" placeholder="Buscar" value={text} onChange={(e) => setText(e.target.value)} />
                </div>
                <Select.Root value={project} onValueChange={(v) => open({ projeto: v ?? "" })} items={[{ value: "", label: "Todos os projetos" }, ...projects.map((p) => ({ value: p, label: p }))]}>
                  <Select.Trigger className="select" aria-label="Projeto">
                    <Select.Value />
                    <Select.Icon>
                      <Icon name="chevron" />
                    </Select.Icon>
                  </Select.Trigger>
                  <Select.Portal>
                    <Select.Positioner sideOffset={6} alignItemWithTrigger={false}>
                      <Select.Popup className="options">
                        {["", ...projects].map((p) => (
                          <Select.Item key={p} value={p} className="option">
                            <Select.ItemText>{p || "Todos os projetos"}</Select.ItemText>
                            <Select.ItemIndicator>
                              <Icon name="decisions" />
                            </Select.ItemIndicator>
                          </Select.Item>
                        ))}
                      </Select.Popup>
                    </Select.Positioner>
                  </Select.Portal>
                </Select.Root>
                <ToggleGroup multiple value={chosen} onValueChange={(v) => setChosen(v as Kind[])} aria-label="Tipos" className="toggles">
                  {kinds.map((k) => (
                    <Toggle key={k} value={k}>
                      <i className="swatch" data-kind={k} />
                      {kindNames[k]}
                    </Toggle>
                  ))}
                </ToggleGroup>
              </div>
              <p className="summary" role="status">
                {plural(found.length, "memória", "memórias")}
                {found.length !== m.current.length && ` de ${count(m.current.length)}`}
              </p>
              {found.length === 0 ? (
                <Empty title={m.current.length ? "Nada com esses filtros" : "A memória está vazia"}>
                  <p>{m.current.length ? "Tente outra palavra ou outro projeto." : "As regras que você ditar aos agentes aparecem aqui."}</p>
                </Empty>
              ) : (
                <ul className="items">
                  {found.map((i) => (
                    <li key={i.id}>
                      <button type="button" className="item" onClick={() => open({ item: i.id })} aria-haspopup="dialog">
                        <i className="swatch" data-kind={i.kind} />
                        <span className="item-text">
                          <b>{i.title}</b>
                          <small>
                            {i.project}
                            {i.module && ` / ${i.module}`} · {kindNames[i.kind]}
                          </small>
                        </span>
                        <Flags item={i} />
                        <small className="item-date">{i.scheduled ? `começa em ${day(i.valid_from)}` : ago(i.valid_from)}</small>
                      </button>
                    </li>
                  ))}
                </ul>
              )}
              <Sheet side open={selected !== undefined} onClose={() => open({ item: "" })} title={selected?.title ?? ""}>
                {selected && <Detail item={selected} memory={m} onRemoved={() => open({ item: "" })} />}
              </Sheet>
            </>
          );
        }}
      </Loaded>
    </Page>
  );
}

const Flags = ({ item }: { item: Item }) => (
  <span className="flags">
    {!item.approved && <em>não revisada</em>}
    {item.needs_review && <em>em dúvida</em>}
    {item.drift.length > 0 && <em>código mudou</em>}
  </span>
);

function Detail({ item, memory, onRemoved }: { item: Item; memory: Memory; onRemoved: () => void }) {
  const { run } = useAction();
  const earlier = memory.past.filter((p) => p.project === item.project && p.module === item.module && p.topic === item.topic);
  return (
    <div className="detail">
      <p className="meta">
        <KindTag kind={item.kind} /> {item.project}
        {item.module && ` / ${item.module}`}
      </p>
      <Flags item={item} />
      <p className="body">{item.body}</p>
      {item.said && (
        <figure className="quote">
          <blockquote>{item.said}</blockquote>
          <figcaption>o que você pediu</figcaption>
        </figure>
      )}
      <h3>Como chegou até aqui</h3>
      <ol className="history">
        <li data-kind={item.kind} data-current>
          <small>
            {item.scheduled ? "a partir de" : "desde"} {day(item.valid_from)}
            {item.until && ` até ${day(item.until)}`}
          </small>
          <p>{item.title}</p>
        </li>
        {earlier.map((p) => (
          <li key={p.id + p.valid_from}>
            <small>
              {day(p.valid_from)} até {day(p.until)}
            </small>
            <p>{p.title}</p>
          </li>
        ))}
      </ol>
      <p className="note">
        Assunto: <code>{item.topic}</code>, número {item.ref}
      </p>
      <Confirm
        trigger="Retirar da memória"
        title="Retirar da memória?"
        action="Retirar"
        onConfirm={async () => {
          await run(() => post(`items/${item.id}/retract`), "Retirada da memória.");
          onRemoved();
        }}
      >
        Os agentes deixam de receber “{item.title}” na próxima sessão.
      </Confirm>
    </div>
  );
}
