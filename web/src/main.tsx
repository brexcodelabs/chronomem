import { CSPProvider } from "@base-ui/react/csp-provider";
import { StrictMode, useEffect, useState } from "react";
import { createRoot } from "react-dom/client";
import { forget, get, messageOf, post, useResource, whenSignedOut } from "./api";
import { count } from "./format";
import mark from "./mark.svg";
import { Link, useRoute } from "./router";
import { ConnectionsScreen } from "./screens/connections";
import { DecisionsScreen } from "./screens/decisions";
import { LoginScreen } from "./screens/login";
import { MemoryScreen } from "./screens/memory";
import { OverviewScreen } from "./screens/overview";
import { ProjectsScreen } from "./screens/projects";
import "./styles.css";
import { Button, Icon, type IconName, Toasts, toasts } from "./ui";

const screens: { path: string; name: string; icon: IconName; view: () => React.ReactNode }[] = [
  { path: "", name: "Visão geral", icon: "overview", view: OverviewScreen },
  { path: "decidir", name: "Para decidir", icon: "decisions", view: DecisionsScreen },
  { path: "memoria", name: "Memória", icon: "memory", view: MemoryScreen },
  { path: "projetos", name: "Projetos", icon: "projects", view: ProjectsScreen },
  { path: "conexoes", name: "Conexões", icon: "connections", view: ConnectionsScreen },
];

function Shell({ onSignOut }: { onSignOut: () => void }) {
  const { screen } = useRoute();
  const decisions = useResource("decisions").data;
  const waiting = decisions ? decisions.proposals.length + decisions.drifted.length : 0;
  const current = screens.find((s) => s.path === screen) ?? screens[0]!;
  const View = current.view;

  useEffect(() => {
    document.title = `${current.name} · ChronoMem`;
  }, [current]);

  const [first] = useState(screen);
  useEffect(() => {
    if (screen === first && !document.activeElement?.closest("nav")) return;
    window.scrollTo(0, 0);
    document.querySelector<HTMLElement>("h1")?.focus({ preventScroll: true }); // o leitor de tela anuncia a tela nova
  }, [screen, first]);

  const signOut = async () => {
    try {
      await post("logout");
      onSignOut();
    } catch (error) {
      toasts.add({ title: messageOf(error), priority: "high", type: "error" });
    }
  };

  return (
    <div className="shell">
      <a className="skip" href="#conteudo">
        Ir para o conteúdo
      </a>
      <div className="sidebar">
        <p className="brand">
          <img src={mark} alt="" width="28" height="28" />
          ChronoMem
        </p>
        <nav aria-label="Telas">
          {screens.map((s) => (
            <Link key={s.path} to={s.path} aria-current={s === current ? "page" : undefined}>
              <Icon name={s.icon} />
              <span>{s.name}</span>
              {s.path === "decidir" && waiting > 0 && (
                <b className="badge">
                  {count(waiting)}
                  <span className="hidden"> esperando</span>
                </b>
              )}
            </Link>
          ))}
        </nav>
        <div className="account">
          <p>
            Administrador
            <small>{location.host}</small>
          </p>
          <button type="button" className="icon-button" onClick={signOut} aria-label="Sair" title="Sair">
            <Icon name="out" />
          </button>
        </div>
      </div>
      <main id="conteudo" key={current.path} tabIndex={-1}>
        <View />
      </main>
    </div>
  );
}

function App() {
  const [session, setSession] = useState<"checking" | "in" | "out" | { error: string }>("checking");
  const check = () => {
    setSession("checking");
    get<{ authenticated: boolean }>("session").then(
      (s) => setSession(s.authenticated ? "in" : "out"),
      (error: unknown) => setSession({ error: messageOf(error) }),
    );
  };
  useEffect(() => {
    whenSignedOut(() => {
      forget();
      setSession("out");
    });
    check();
  }, []);

  if (session === "checking") return null;
  if (session === "in")
    return (
      <Shell
        onSignOut={() => {
          forget();
          setSession("out");
        }}
      />
    );
  if (session === "out") return <LoginScreen onEnter={() => setSession("in")} />;
  return (
    <main className="login">
      <h1>Sem contato com o servidor</h1>
      <p role="alert">{session.error}</p>
      <Button tone="primary" onClick={check}>
        Tentar de novo
      </Button>
    </main>
  );
}

const root = document.getElementById("root");
if (!root) throw new Error("falta #root em index.html");
createRoot(root).render(
  <StrictMode>
    <CSPProvider disableStyleElements>
      <App />
      <Toasts />
    </CSPProvider>
  </StrictMode>,
);
