import { Radio } from "@base-ui/react/radio";
import { RadioGroup } from "@base-ui/react/radio-group";
import { useState } from "react";
import { type Agent, useResource } from "../api";
import { agentNames, ago, connectCommand, count, plural } from "../format";
import { Link } from "../router";
import { Button, Command, Empty, Icon, Loaded, Page, Sheet } from "../ui";

const automatic: Agent[] = ["claude_code", "codex"];

export function ProjectsScreen() {
  const projects = useResource("projects");
  const [linking, setLinking] = useState(false);
  const [agent, setAgent] = useState<Agent>("claude_code");

  return (
    <Page
      title="Projetos"
      lead="Cada pasta ligada a um agente vira um projeto. Um projeto pode juntar várias pastas e computadores."
      action={
        <Button tone="primary" icon="plus" onClick={() => setLinking(true)}>
          Ligar uma pasta
        </Button>
      }
    >
      <Loaded from={projects}>
        {(list) =>
          list.length === 0 ? (
            <Empty title="Nenhum projeto ainda">
              <p>O primeiro aparece quando você liga a pasta de um projeto.</p>
            </Empty>
          ) : (
            <ul className="projects">
              {list.map((p) => (
                <li key={p.id} className="panel project">
                  <div className="project-head">
                    <h2>
                      <Link to={`memoria?projeto=${p.slug}`}>{p.name}</Link>
                    </h2>
                    <p className="note">
                      {p.last_turn ? `Último pedido ${ago(p.last_turn)}` : "Nenhum pedido ainda"}
                      {p.agents.length > 0 && ` · ${p.agents.map((a) => agentNames[a]).join(", ")}`}
                    </p>
                  </div>
                  <p className="project-total">
                    <strong>{count(p.memories)}</strong> {p.memories === 1 ? "memória" : "memórias"}
                  </p>
                  <ul className="folders" aria-label={`Pastas de ${p.name}`}>
                    {p.folders.map((f) => (
                      <li key={f.machine + f.path}>
                        <Icon name="projects" />
                        <code>{f.path}</code>
                        <small>{f.machine}</small>
                      </li>
                    ))}
                    {p.folders.length === 0 && <li className="note">Nenhuma pasta ligada</li>}
                  </ul>
                  <p className="project-foot">
                    <span className="note">{plural(p.turns, "pedido", "pedidos")}</span>
                    {p.pending > 0 && <Link to="decidir">{plural(p.pending, "espera você", "esperam você")}</Link>}
                  </p>
                </li>
              ))}
            </ul>
          )
        }
      </Loaded>
      <Sheet open={linking} onClose={() => setLinking(false)} title="Ligar uma pasta">
        <p className="dialog-text">Em um computador que já está conectado, abra o terminal na pasta do projeto e cole:</p>
        <RadioGroup value={agent} onValueChange={(v) => setAgent(v as Agent)} aria-label="Agente" className="segmented">
          {automatic.map((a) => (
            <label key={a}>
              <Radio.Root value={a} />
              {agentNames[a]}
            </label>
          ))}
        </RadioGroup>
        <Command text={connectCommand(agent)} />
        <p className="note">
          Computador novo? Gere um código em <Link to="conexoes">Conexões</Link>.
        </p>
      </Sheet>
    </Page>
  );
}
