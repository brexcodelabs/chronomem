import { Radio } from "@base-ui/react/radio";
import { RadioGroup } from "@base-ui/react/radio-group";
import { type FormEvent, useState } from "react";
import { type Agent, type Code, type Connection, get, messageOf, post, refresh, useResource } from "../api";
import { agentNames, connectCommand, day, plural, presence } from "../format";
import { Button, Command, Confirm, CopyButton, Empty, Icon, Loaded, Page, PresenceTag, Sheet, toasts, useAction } from "../ui";

const agents = Object.keys(agentNames).filter((a) => a !== "human") as Agent[];
const WAIT_POLL_MS = 2_000;

interface Issued extends Code {
  machine: string;
  agent: Agent;
}

export function ConnectionsScreen() {
  const connections = useResource("connections");
  const [creating, setCreating] = useState(false);
  const [issued, setIssued] = useState<Issued | null>(null);

  return (
    <Page
      title="Conexões"
      lead="Cada código liga um agente em um computador. Para outra pessoa, gere um código só dela: dá para encerrar sem afetar os seus."
      action={
        <Button tone="primary" icon="plus" onClick={() => setCreating(true)}>
          Gerar código
        </Button>
      }
    >
      <Loaded from={connections}>
        {(list) => {
          const open = list.filter((c) => c.state !== "revogado");
          const closed = list.filter((c) => c.state === "revogado");
          const machines = [...Map.groupBy(open, (c) => c.machine)];
          const used = open.filter((c) => c.last_used).length;
          return (
            <>
              {open.length === 0 ? (
                <Empty title="Nenhum computador ligado">
                  <p>Gere um código, cole o comando no terminal e o computador aparece aqui.</p>
                </Empty>
              ) : (
                <>
                  <p className="summary">
                    {plural(machines.length, "computador", "computadores")}, {plural(open.length, "código", "códigos")}, {used === open.length ? "todos já conectaram" : `${plural(used, "já conectou", "já conectaram")}`}
                  </p>
                  <ul className="machines">
                    {machines.map(([machine, own]) => (
                      <li key={machine} className="panel machine">
                        <div className="machine-head">
                          <span className="device" data-live={own.some((c) => presence(c) === "live") || undefined}>
                            <Icon name="connections" />
                          </span>
                          <h2>{machine}</h2>
                        </div>
                        <ul>
                          {own.map((c) => (
                            <Row key={c.id} connection={c} onIssued={setIssued} />
                          ))}
                        </ul>
                      </li>
                    ))}
                  </ul>
                </>
              )}
              {closed.length > 0 && (
                <details className="closed">
                  <summary>{plural(closed.length, "código encerrado", "códigos encerrados")}</summary>
                  <ul className="mini">
                    {closed.map((c) => (
                      <li key={c.id}>
                        <span>
                          {c.machine} <small>{agentNames[c.agent]}</small>
                        </span>
                        <small>criado em {day(c.created_at)}</small>
                      </li>
                    ))}
                  </ul>
                </details>
              )}
            </>
          );
        }}
      </Loaded>
      <Sheet open={creating} onClose={() => setCreating(false)} title="Gerar código">
        <CreateForm
          onIssued={(next) => {
            setCreating(false);
            setIssued(next);
          }}
        />
      </Sheet>
      <Sheet open={issued !== null} onClose={() => setIssued(null)} title={issued ? `${agentNames[issued.agent]} em ${issued.machine}` : ""}>
        {issued && <Waiting issued={issued} onClose={() => setIssued(null)} />}
      </Sheet>
    </Page>
  );
}

function Row({ connection: c, onIssued }: { connection: Connection; onIssued: (issued: Issued) => void }) {
  const [code, setCode] = useState("");
  const { busy, run } = useAction();
  const read = async () => (await get<Code>(`connections/${c.id}/code`)).code;

  const show = async () => {
    if (code) return setCode("");
    try {
      setCode(await read());
    } catch (error) {
      toasts.add({ title: messageOf(error), priority: "high", type: "error" });
    }
  };
  const renew = async () => {
    const next = await run(() => post<Code>(`connections/${c.id}/renew`));
    if (next) onIssued({ ...next, machine: c.machine, agent: c.agent });
  };

  return (
    <li className="connection" aria-busy={busy}>
      <div className="connection-head">
        <h3>{agentNames[c.agent]}</h3>
        <PresenceTag connection={c} />
      </div>
      <p className="note">
        {c.projects.length > 0 ? `${c.projects.join(", ")} · ${plural(c.turns, "pedido", "pedidos")} · ` : ""}
        {c.state === "ativo" && `vale até ${day(c.expires_at)}`}
      </p>
      {c.viewable && c.state === "ativo" ? (
        <div className="code">
          <code>{code || "cmk_" + "•".repeat(20)}</code>
          <Button icon="eye" onClick={show} aria-expanded={code !== ""}>
            {code ? "Esconder" : "Ver código"}
          </Button>
          <CopyButton text={read} />
        </div>
      ) : (
        c.state === "ativo" && <p className="note">Código criado fora do painel, então não dá para mostrar. Troque por um novo se quiser ver.</p>
      )}
      <div className="connection-actions">
        {presence(c) === "waiting" && c.viewable && (
          <Button
            onClick={async () => {
              const same = await run(read);
              if (same) onIssued({ id: c.id, code: same, machine: c.machine, agent: c.agent });
            }}
          >
            Ver comando
          </Button>
        )}
        <Confirm tone="quiet" trigger="Trocar código" title="Trocar o código?" action="Trocar" onConfirm={renew}>
          O código atual para na hora. {agentNames[c.agent]} em “{c.machine}” só volta a guardar memória depois que você rodar o comando novo lá.
        </Confirm>
        <Confirm trigger="Encerrar" title="Encerrar esta conexão?" action="Encerrar" onConfirm={() => run(() => post(`connections/${c.id}/revoke`), "Conexão encerrada.")}>
          {agentNames[c.agent]} em “{c.machine}” perde o acesso na hora. O que ele já guardou continua na memória.
        </Confirm>
      </div>
    </li>
  );
}

function CreateForm({ onIssued }: { onIssued: (issued: Issued) => void }) {
  const [machine, setMachine] = useState("");
  const [agent, setAgent] = useState<Agent>("claude_code");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const known = [...new Set(useResource("connections").data?.filter((c) => c.state === "ativo").map((c) => c.machine))];

  const create = async (event: FormEvent) => {
    event.preventDefault();
    setBusy(true);
    setError("");
    try {
      const made = await post<Code>("connections", { machine, agent });
      void refresh();
      onIssued({ ...made, machine: machine.trim(), agent });
    } catch (problem) {
      setError(messageOf(problem));
      setBusy(false);
    }
  };

  return (
    <form className="form" onSubmit={create}>
      <label htmlFor="computador">Nome do computador</label>
      <input id="computador" className="input" list="computadores" maxLength={60} required autoFocus autoComplete="off" placeholder="PC do João" value={machine} onChange={(e) => setMachine(e.target.value)} aria-describedby="computador-erro" aria-invalid={error !== ""} />
      <datalist id="computadores">
        {known.map((name) => (
          <option key={name} value={name} />
        ))}
      </datalist>
      <span id="agente">Agente</span>
      <RadioGroup value={agent} onValueChange={(v) => setAgent(v as Agent)} aria-labelledby="agente" className="choices">
        {agents.map((a) => (
          <label key={a}>
            <Radio.Root value={a} />
            {agentNames[a]}
          </label>
        ))}
      </RadioGroup>
      {agent === "antigravity" && <p className="note">No Antigravity, o comando grava o código e liga a pasta. O resto da configuração ainda é manual.</p>}
      <p className="note">Quem recebe o código consegue ligar pastas aos seus projetos e ler a memória deles.</p>
      <p id="computador-erro" className="form-error" role="alert">
        {error}
      </p>
      <Button tone="primary" type="submit" disabled={busy}>
        {busy ? "Gerando…" : "Gerar código"}
      </Button>
    </form>
  );
}

/** Espera o primeiro uso do código: a pessoa vê na hora que o computador conectou. */
function Waiting({ issued, onClose }: { issued: Issued; onClose: () => void }) {
  const connection = useResource("connections", WAIT_POLL_MS).data?.find((c) => c.id === issued.id);
  const connected = Boolean(connection?.last_used);
  return (
    <>
      <ol className="steps">
        <li>No computador “{issued.machine}”, abra o terminal na pasta do projeto.</li>
        <li>
          Cole este comando:
          <Command text={connectCommand(issued.agent, issued.code)} />
        </li>
      </ol>
      <p className="waiting" role="status" data-connected={connected || undefined}>
        <i className="lamp" />
        {connected ? "Conectado. Este computador já fala com o ChronoMem." : "Esperando o computador conectar…"}
      </p>
      <p className="note">O instalador atende Linux de 64 bits, inclusive o WSL no Windows. O código fica guardado em Conexões.</p>
      <div className="dialog-actions">
        <Button tone={connected ? "primary" : "quiet"} onClick={onClose}>
          {connected ? "Concluir" : "Fechar"}
        </Button>
      </div>
    </>
  );
}
