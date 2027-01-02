import { OTPField } from "@base-ui/react/otp-field";
import { type FormEvent, useRef, useState } from "react";
import { messageOf, post } from "../api";
import mark from "../mark.svg";
import { Button } from "../ui";

const LENGTH = 6;

export function LoginScreen({ onEnter }: { onEnter: () => void }) {
  const [password, setPassword] = useState("");
  const [code, setCode] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const passwordInput = useRef<HTMLInputElement>(null);

  const enter = async (value: string) => {
    if (busy) return;
    if (!password || value.length < LENGTH) {
      setError(password ? "Digite os 6 números do aplicativo de códigos." : "Digite a senha.");
      if (!password) passwordInput.current?.focus();
      return;
    }
    setBusy(true);
    setError("");
    try {
      await post("login", { password, code: value });
      onEnter();
    } catch (problem) {
      setError(messageOf(problem));
      setCode("");
      setBusy(false);
    }
  };

  return (
    <main className="login">
      <img src={mark} alt="" width="64" height="64" />
      <h1>ChronoMem</h1>
      <p className="lead">O que seus agentes sabem, e desde quando.</p>
      <form
        onSubmit={(event: FormEvent) => {
          event.preventDefault();
          void enter(code);
        }}
      >
        <input className="hidden" name="username" autoComplete="username" value="administrador" readOnly tabIndex={-1} aria-hidden="true" />
        <label htmlFor="senha">Senha</label>
        <input ref={passwordInput} id="senha" className="input" type="password" autoComplete="current-password" autoFocus value={password} onChange={(e) => setPassword(e.target.value)} />
        <label htmlFor="codigo">Código do celular</label>
        <OTPField.Root id="codigo" className="otp" length={LENGTH} value={code} onValueChange={setCode} onValueComplete={(value) => password && void enter(value)}>
          {Array.from({ length: LENGTH }, (_, i) => (
            <OTPField.Input key={i} className="input" aria-label={i === 0 ? undefined : `Número ${i + 1} de ${LENGTH}`} />
          ))}
        </OTPField.Root>
        <p className="form-error" role="alert">
          {error}
        </p>
        <Button tone="primary" type="submit" disabled={busy}>
          {busy ? "Entrando…" : "Entrar"}
        </Button>
      </form>
    </main>
  );
}
