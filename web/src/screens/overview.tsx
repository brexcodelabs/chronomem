import { useResource } from "../api";
import { agentNames, ago, count, dollars, kindNames, kinds, megabytes, plural, presence } from "../format";
import { go, Link } from "../router";
import { Timeline } from "../timeline";
import { Empty, Icon, Loaded, Page, PresenceTag } from "../ui";

const turnState = { queued: "Na fila", noise: "Nada a guardar", failed: "Falhou", extracted: "Lido" } as const;

export function OverviewScreen() {
  const overview = useResource("overview");
  const memory = useResource("memory");
  const connections = useResource("connections").data?.filter((c) => c.state === "ativo");
  const connected = connections?.filter((c) => c.last_used) ?? [];
  const decisions = useResource("decisions").data;
  const waiting = decisions ? decisions.proposals.length + decisions.drifted.length : 0;
  const live = connected.filter((c) => presence(c) === "live").length;

  return (
    <Page title="Visão geral">
      <Loaded from={overview}>
        {(o) => (
          <>
            {o.paused && (
              <div className="banner" role="alert">
                <Icon name="alert" />
                <p>A leitura dos pedidos está parada: {o.paused}</p>
              </div>
            )}
            {waiting > 0 && (
              <Link to="decidir" className="banner call">
                <p>{plural(waiting, "mudança espera", "mudanças esperam")} a sua decisão</p>
                <Icon name="arrow" />
              </Link>
            )}
            <section className="hero" aria-labelledby="total">
              <h2 id="total">
                <strong>{count(o.memories)}</strong>
                {o.memories === 1 ? "memória valendo agora" : "memórias valendo agora"}
              </h2>
              <dl className="facts">
                {memory.data &&
                  kinds.map((kind) => (
                    <div key={kind}>
                      <dt>
                        <i className="swatch" data-kind={kind} />
                        {kindNames[kind]}
                      </dt>
                      <dd>{count(memory.data!.current.filter((i) => i.kind === kind && !i.scheduled).length)}</dd>
                    </div>
                  ))}
              </dl>
            </section>
            <Loaded from={memory}>
              {(m) =>
                m.current.length > 0 ? (
                  <section className="panel" aria-labelledby="linha">
                    <h2 id="linha">Desde quando cada coisa vale</h2>
                    <Timeline memory={m} onOpen={(id) => go(`memoria?item=${id}`)} />
                  </section>
                ) : (
                  <Empty title="A memória está vazia">
                    <p>Ligue um computador e use o agente normalmente. As regras que você ditar aparecem aqui.</p>
                    <Link to="conexoes" className="button primary">
                      Ligar um computador
                    </Link>
                  </Empty>
                )
              }
            </Loaded>
            <div className="columns">
              <section className="panel" aria-labelledby="pedidos">
                <h2 id="pedidos">Últimos pedidos</h2>
                {o.recent_turns.length === 0 && <p className="note">Nenhum pedido ainda.</p>}
                <ol className="turns">
                  {o.recent_turns.slice(0, 7).map((t) => (
                    <li key={t.id}>
                      <p>{t.said || "Pedido sem texto"}</p>
                      <small>
                        {t.project} · {agentNames[t.agent]}
                        {t.machine && ` em ${t.machine}`} · {ago(t.occurred_at)}
                      </small>
                      <span className={t.learned ? "learned" : "note"}>{t.learned ? plural(t.learned, "memória", "memórias") : turnState[t.state]}</span>
                    </li>
                  ))}
                </ol>
              </section>
              <div className="stack">
                <section className="panel" aria-labelledby="conectados">
                  <h2 id="conectados">{connections ? plural(connected.length, "conexão em uso", "conexões em uso") : "Conexões"}</h2>
                  <p className="note">{live ? `${count(live)} ${live === 1 ? "ativa" : "ativas"} agora` : "Nenhuma ativa agora"}</p>
                  <ul className="mini">
                    {connected.slice(0, 5).map((c) => (
                      <li key={c.id}>
                        <span>
                          {c.machine} <small>{agentNames[c.agent]}</small>
                        </span>
                        <PresenceTag connection={c} />
                      </li>
                    ))}
                  </ul>
                  <Link to="conexoes" className="more">
                    Ver conexões <Icon name="arrow" />
                  </Link>
                </section>
                <section className="panel" aria-labelledby="servidor">
                  <h2 id="servidor">Servidor</h2>
                  <dl className="rows">
                    <div>
                      <dt>Projetos</dt>
                      <dd>{count(o.projects)}</dd>
                    </div>
                    <div>
                      <dt>Pedidos nos últimos 7 dias</dt>
                      <dd>{count(o.turns_week)}</dd>
                    </div>
                    <div>
                      <dt>Pedidos na fila</dt>
                      <dd>{count(o.queue.queued)}</dd>
                    </div>
                    <div>
                      <dt>Gasto em 24 horas</dt>
                      <dd>{dollars(o.queue.spent_day)}</dd>
                    </div>
                    <div>
                      <dt>Tamanho do banco</dt>
                      <dd>{megabytes(o.database_bytes)}</dd>
                    </div>
                  </dl>
                </section>
              </div>
            </div>
          </>
        )}
      </Loaded>
    </Page>
  );
}
