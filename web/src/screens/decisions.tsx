import { Checkbox } from "@base-ui/react/checkbox";
import { useState } from "react";
import { type Item, post, type Proposal, useResource } from "../api";
import { agentNames, ago, day, isoDay, moment, sourceNames } from "../format";
import { Button, Confirm, Empty, Icon, KindTag, Loaded, Page, useAction } from "../ui";

export function DecisionsScreen() {
  const decisions = useResource("decisions");
  const failed = useResource("overview").data?.queue.failed ?? [];
  const { busy, run } = useAction();
  return (
    <Page title="Para decidir" lead="O que você dita vale na hora. O que o agente deduziu sozinho espera aqui.">
      <Loaded from={decisions}>
        {(d) => (
          <>
            {d.proposals.length + d.drifted.length + failed.length === 0 && (
              <Empty title="Tudo decidido">
                <p>Mudanças novas aparecem aqui quando um agente termina um pedido.</p>
              </Empty>
            )}
            {d.proposals.length > 0 && (
              <section aria-label="Propostas" className="cards">
                {d.proposals.map((p) => (
                  <ProposalCard key={p.id} proposal={p} />
                ))}
              </section>
            )}
            {d.drifted.length > 0 && (
              <section aria-labelledby="mudou" className="cards">
                <h2 id="mudou">O código mudou. A regra ainda vale?</h2>
                {d.drifted.map((i) => (
                  <DriftCard key={i.id} item={i} />
                ))}
              </section>
            )}
            {failed.length > 0 && (
              <section aria-labelledby="falhas" className="cards">
                <h2 id="falhas">Pedidos que não deu para ler</h2>
                {failed.map((f) => (
                  <article key={f.id} className="panel card">
                    <p>{f.reason}</p>
                    <p className="note">
                      {f.project} · {agentNames[f.agent]} · {moment(f.occurred_at)}
                    </p>
                    <div className="card-actions">
                      <Button disabled={busy} onClick={() => run(() => post(`episodes/${f.id}/retry`), "Pedido devolvido à fila.")}>
                        Tentar de novo
                      </Button>
                    </div>
                  </article>
                ))}
              </section>
            )}
            {d.recent.length > 0 && (
              <section aria-labelledby="ditadas" className="cards">
                <h2 id="ditadas">Ditadas por você nos últimos 7 dias</h2>
                <p className="note">Já estão valendo. Confira se o texto diz o que você quis dizer.</p>
                {d.recent.map((i) => (
                  <DictatedCard key={i.id} item={i} />
                ))}
              </section>
            )}
          </>
        )}
      </Loaded>
    </Page>
  );
}

const Meta = ({ of }: { of: Proposal | Item }) => (
  <p className="meta">
    <KindTag kind={of.kind} /> {of.project}
    {of.module && ` / ${of.module}`}
  </p>
);

function ProposalCard({ proposal: p }: { proposal: Proposal }) {
  const proposed = isoDay(p.valid_from);
  const [from, setFrom] = useState(proposed);
  const [same, setSame] = useState(false);
  const { busy, run } = useAction();
  const older = p.replaces.find((r) => Date.parse(r.valid_from) > Date.parse(p.valid_from));
  return (
    <article className="panel card" aria-labelledby={`t${p.id}`}>
      <Meta of={p} />
      <h3 id={`t${p.id}`}>{p.title}</h3>
      {p.contradicts && <Warning>Contradiz o valor atual, e o pedido não explicou a mudança.</Warning>}
      {older && <Warning>É mais antiga que o valor atual. Aprovar com esta data apaga o valor mais novo.</Warning>}
      <dl className="change">
        {p.replaces.map((r) => (
          <div key={r.ref} className="before">
            <dt>
              {r.similar ? "Assunto parecido" : "Hoje"}, desde {day(r.valid_from)}
            </dt>
            <dd>{r.body}</dd>
          </div>
        ))}
        <div className="after">
          <dt>{p.replaces.some((r) => !r.similar) ? "Passa a ser" : "Novo"}</dt>
          <dd>{p.body}</dd>
        </div>
      </dl>
      {p.reason && <p>Motivo: {p.reason}</p>}
      {p.quotes.map((q) => (
        <figure key={q.quote} className="quote">
          <blockquote>{q.quote}</blockquote>
          <figcaption>
            {sourceNames[q.source] ?? q.source}, {agentNames[q.agent as keyof typeof agentNames] ?? q.agent}, {ago(p.proposed_at)}
          </figcaption>
        </figure>
      ))}
      {p.quotes.length === 0 && <Warning>Sem nenhuma prova. O mais seguro é recusar.</Warning>}
      {p.similar_topic && (
        <label className="check">
          <Checkbox.Root checked={same} onCheckedChange={setSame} className="checkbox">
            <Checkbox.Indicator>
              <Icon name="decisions" />
            </Checkbox.Indicator>
          </Checkbox.Root>
          É o mesmo assunto: trocar o valor atual
        </label>
      )}
      <form
        className="card-actions"
        onSubmit={(event) => {
          event.preventDefault();
          // Sem mudança na data, vale o instante exato do pedido.
          void run(() => post(`items/${p.id}/approve`, { valid_from: from === proposed ? "" : from, same_topic: same }), "Aprovada. Vale a partir da próxima sessão dos agentes.");
        }}
      >
        <label className="date">
          Vale desde
          <input className="input" type="date" required value={from} onChange={(e) => setFrom(e.target.value)} />
        </label>
        <Button disabled={busy} onClick={() => run(() => post(`items/${p.id}/reject`), "Recusada. Nada mudou.")} aria-describedby={`t${p.id}`}>
          Recusar
        </Button>
        <Button tone="primary" type="submit" disabled={busy} aria-describedby={`t${p.id}`}>
          Aprovar
        </Button>
      </form>
    </article>
  );
}

function DriftCard({ item }: { item: Item }) {
  const { busy, run } = useAction();
  return (
    <article className="panel card" aria-labelledby={`c${item.id}`}>
      <Meta of={item} />
      <h3 id={`c${item.id}`}>{item.title}</h3>
      <p>{item.body}</p>
      {item.drift.map((d) => (
        <dl key={d.path + d.was} className="change source">
          <div className="before">
            <dt>Antes, em {d.path}</dt>
            <dd>{d.was}</dd>
          </div>
          <div className="after">
            <dt>Agora</dt>
            <dd>{d.now ?? "O trecho não existe mais, ou contém um segredo que não foi enviado."}</dd>
          </div>
        </dl>
      ))}
      <div className="card-actions">
        <Confirm trigger="Retirar da memória" title="Retirar da memória?" action="Retirar" onConfirm={() => run(() => post(`items/${item.id}/retract`), "Retirada da memória.")}>
          Os agentes deixam de receber “{item.title}” na próxima sessão.
        </Confirm>
        <Button tone="primary" disabled={busy} onClick={() => run(() => post(`items/${item.id}/reanchor`), "Regra mantida.")}>
          Ainda vale
        </Button>
      </div>
    </article>
  );
}

function DictatedCard({ item }: { item: Item }) {
  const { run } = useAction();
  return (
    <article className="panel card" aria-labelledby={`r${item.id}`}>
      <Meta of={item} />
      <h3 id={`r${item.id}`}>{item.title}</h3>
      <p>{item.body}</p>
      {item.said && (
        <figure className="quote">
          <blockquote>{item.said}</blockquote>
          <figcaption>
            seu pedido, {item.scheduled ? "vale a partir de" : "vale desde"} {day(item.valid_from)}
          </figcaption>
        </figure>
      )}
      {item.from_code && <Warning>Você mandou mudar sem dizer o número. O valor veio do código.</Warning>}
      <div className="card-actions">
        <Confirm trigger="Desfazer" title="Desfazer esta regra?" action="Desfazer" onConfirm={() => run(() => post(`items/${item.id}/undo`), "Regra desfeita.")}>
          {item.previous ? `Volta a valer: ${item.previous}` : "A regra sai da memória."}
        </Confirm>
      </div>
    </article>
  );
}

const Warning = ({ children }: { children: string }) => (
  <p className="warning">
    <Icon name="alert" />
    {children}
  </p>
);
