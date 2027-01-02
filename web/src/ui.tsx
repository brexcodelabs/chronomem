import { AlertDialog } from "@base-ui/react/alert-dialog";
import { Button as BaseButton } from "@base-ui/react/button";
import { Dialog } from "@base-ui/react/dialog";
import { Toast } from "@base-ui/react/toast";
import { type ComponentProps, type ReactNode, useEffect, useRef, useState } from "react";
import { type Connection, type Kind, messageOf, refresh } from "./api";
import { kindNames, presence, presenceText } from "./format";

const paths = {
  overview: "M4 7h5m4 0h7M4 12h9m4 0h3M4 17h16",
  connections: "M4 6.5A1.5 1.5 0 0 1 5.5 5h13A1.5 1.5 0 0 1 20 6.5V15H4zM2.5 18.5h19",
  projects: "M3.5 7A1.5 1.5 0 0 1 5 5.5h4l2 2.5h8A1.5 1.5 0 0 1 20.5 9.5v7.5a1.5 1.5 0 0 1-1.5 1.5H5A1.5 1.5 0 0 1 3.5 17z",
  memory: "M12 4 3.5 8.5 12 13l8.5-4.5zM3.5 12.5 12 17l8.5-4.5M3.5 16.5 12 21l8.5-4.5",
  decisions: "m4 12.5 5 5L20 6.5",
  plus: "M12 5v14M5 12h14",
  copy: "M9 9h10v11H9zM15 9V4H5v11h4",
  eye: "M2.5 12S6 5.5 12 5.5 21.5 12 21.5 12 18 18.5 12 18.5 2.5 12 2.5 12zM12 9.5a2.5 2.5 0 1 0 0 5 2.5 2.5 0 0 0 0-5z",
  close: "m6 6 12 12M18 6 6 18",
  search: "M10.5 4.5a6 6 0 1 0 0 12 6 6 0 0 0 0-12zM15 15l5 5",
  arrow: "M5 12h14m-5-5 5 5-5 5",
  out: "M14 5H6v14h8M10 12h10m-3.5-3.5L20 12l-3.5 3.5",
  chevron: "m7 10 5 5 5-5",
  alert: "M12 4.5 3 19.5h18zM12 10.5v4M12 17v.1",
} as const;
export type IconName = keyof typeof paths;

export const Icon = ({ name }: { name: IconName }) => (
  <svg className="icon" viewBox="0 0 24 24" aria-hidden="true">
    <path d={paths[name]} />
  </svg>
);

type Tone = "primary" | "quiet" | "danger";

export function Button({ tone = "quiet", icon, children, className = "", ...rest }: { tone?: Tone; icon?: IconName } & Omit<ComponentProps<"button">, "ref">) {
  return (
    <BaseButton {...rest} className={`button ${tone} ${className}`}>
      {icon && <Icon name={icon} />}
      {children}
    </BaseButton>
  );
}

export const toasts = Toast.createToastManager();

export function Toasts() {
  return (
    <Toast.Provider toastManager={toasts} timeout={5000}>
      <Toast.Portal>
        <Toast.Viewport className="toasts">
          <ToastList />
        </Toast.Viewport>
      </Toast.Portal>
    </Toast.Provider>
  );
}

function ToastList() {
  const { toasts: open } = Toast.useToastManager();
  return open.map((toast) => (
    <Toast.Root key={toast.id} toast={toast} className="toast">
      <Toast.Content className="toast-content">
        <Toast.Title className="toast-title" />
        <Toast.Close className="icon-button" aria-label="Fechar aviso">
          <Icon name="close" />
        </Toast.Close>
      </Toast.Content>
    </Toast.Root>
  ));
}

/** Roda uma escrita, avisa o resultado e relê as telas. Devolve undefined se falhou. */
export function useAction(): { busy: boolean; run: <T>(work: () => Promise<T>, done?: string) => Promise<T | undefined> } {
  const [busy, setBusy] = useState(false);
  const run = async <T,>(work: () => Promise<T>, done?: string) => {
    setBusy(true);
    try {
      const result = await work();
      if (done) toasts.add({ title: done });
      await refresh();
      return result;
    } catch (error) {
      toasts.add({ title: messageOf(error), priority: "high", type: "error" });
      await refresh();
      return undefined;
    } finally {
      setBusy(false);
    }
  };
  return { busy, run };
}

export function Confirm({ trigger, tone = "danger", title, children, action, onConfirm }: { trigger: ReactNode; tone?: Tone; title: string; children: ReactNode; action: string; onConfirm: () => void }) {
  return (
    <AlertDialog.Root>
      <AlertDialog.Trigger className={`button ${tone}`}>{trigger}</AlertDialog.Trigger>
      <AlertDialog.Portal>
        <AlertDialog.Backdrop className="backdrop" />
        <AlertDialog.Popup className="dialog small">
          <AlertDialog.Title className="dialog-title">{title}</AlertDialog.Title>
          <AlertDialog.Description className="dialog-text" render={<div />}>
            {children}
          </AlertDialog.Description>
          <div className="dialog-actions">
            <AlertDialog.Close className="button quiet">Cancelar</AlertDialog.Close>
            <AlertDialog.Close className={`button ${tone === "danger" ? "danger solid" : "primary"}`} onClick={onConfirm}>
              {action}
            </AlertDialog.Close>
          </div>
        </AlertDialog.Popup>
      </AlertDialog.Portal>
    </AlertDialog.Root>
  );
}

export function Sheet({ open, onClose, title, side, children }: { open: boolean; onClose: () => void; title: ReactNode; side?: boolean; children: ReactNode }) {
  return (
    <Dialog.Root open={open} onOpenChange={(next) => !next && onClose()}>
      <Dialog.Portal>
        <Dialog.Backdrop className="backdrop" />
        <Dialog.Popup className={side ? "sheet" : "dialog"}>
          <header className="dialog-head">
            <Dialog.Title className="dialog-title">{title}</Dialog.Title>
            <Dialog.Close className="icon-button" aria-label="Fechar">
              <Icon name="close" />
            </Dialog.Close>
          </header>
          {children}
        </Dialog.Popup>
      </Dialog.Portal>
    </Dialog.Root>
  );
}

export function CopyButton({ text, label = "Copiar", tone = "quiet" }: { text: string | (() => Promise<string>); label?: string; tone?: Tone }) {
  const [copied, setCopied] = useState(false);
  const timer = useRef(0);
  useEffect(() => () => clearTimeout(timer.current), []);
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(typeof text === "string" ? text : await text());
      setCopied(true);
      clearTimeout(timer.current);
      timer.current = window.setTimeout(() => setCopied(false), 2000);
    } catch (error) {
      const blocked = error instanceof DOMException;
      toasts.add({ title: blocked ? "O navegador não deixou copiar. Selecione o texto e copie." : messageOf(error), priority: "high", type: "error" });
    }
  };
  return (
    <Button tone={tone} icon={copied ? "decisions" : "copy"} onClick={copy}>
      <span aria-live="polite">{copied ? "Copiado" : label}</span>
    </Button>
  );
}

export const Command = ({ text }: { text: string }) => (
  <div className="command">
    <code tabIndex={0} aria-label="Comando">
      {text}
    </code>
    <CopyButton text={text} label="Copiar comando" tone="primary" />
  </div>
);

export const KindTag = ({ kind }: { kind: Kind }) => (
  <span className="kind">
    <i className="swatch" data-kind={kind} />
    {kindNames[kind]}
  </span>
);

export const PresenceTag = ({ connection }: { connection: Connection }) => (
  <span className="presence" data-state={presence(connection)}>
    <i className="lamp" />
    {presenceText(connection)}
  </span>
);

export function Page({ title, lead, action, children }: { title: string; lead?: ReactNode; action?: ReactNode; children: ReactNode }) {
  return (
    <div className="page">
      <header className="page-head">
        <div>
          <h1 tabIndex={-1}>{title}</h1>
          {lead && <p className="lead">{lead}</p>}
        </div>
        {action}
      </header>
      {children}
    </div>
  );
}

/** Mostra erro ou espera até a primeira leitura. Depois dela, um erro não apaga o que já está na tela. */
export function Loaded<T>({ from, children }: { from: { data?: T; error?: string; retry: () => void }; children: (data: T) => ReactNode }) {
  return (
    <>
      {from.error && (
        <div className="banner" role="alert">
          <Icon name="alert" />
          <p>{from.error}</p>
          <Button onClick={from.retry}>Tentar de novo</Button>
        </div>
      )}
      {from.data !== undefined ? (
        children(from.data)
      ) : from.error ? null : (
        <div className="loading" role="status">
          <span className="hidden">Carregando</span>
          <i />
          <i />
          <i />
        </div>
      )}
    </>
  );
}

export const Empty = ({ title, children }: { title: string; children: ReactNode }) => (
  <div className="empty">
    <h2>{title}</h2>
    <div>{children}</div>
  </div>
);
