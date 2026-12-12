import { useEffect, useState } from "react";
import { api } from "./api";
import { Mark } from "./Icons";
import { parseToken, replaceTo } from "./route";
import { redeemToken } from "./session";
import { ErrorLine } from "./ui";

// A link token may be posted once. This guard keeps a second effect run
// (React StrictMode in development) from posting it again.
const posted = new Set<string>();

export function Login({ onSignedIn }: { onSignedIn: () => void }) {
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [pasted, setPasted] = useState("");

  const signIn = (token: string) => {
    setBusy(true);
    setError(null);
    // The token leaves the address bar before the request is sent.
    redeemToken(token, {
      removeFragment: () => replaceTo("/login", "#/login"),
      login: (t) => api.login(t),
    })
      .then(() => {
        replaceTo("/", "#/");
        onSignedIn();
      })
      .catch((e: unknown) => {
        setError(e instanceof Error ? e.message : "Sign-in failed. Run: fartex login-link");
      })
      .finally(() => setBusy(false));
  };

  useEffect(() => {
    document.title = "Sign in - fartex";
    const token = parseToken(window.location.hash);
    if (!token || posted.has(token)) return;
    posted.add(token);
    signIn(token);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  return (
    <main className="login">
      <div className="login-card">
        <div className="login-brand">
          <Mark />
          <span className="brand-name">fartex</span>
        </div>
        <h1>Sign in</h1>
        {busy && <p role="status">Signing in...</p>}
        {error && <ErrorLine message={error} />}
        <p>
          Run <code>fartex login-link</code> in a terminal. Open the link it prints, or paste it below. A link works once and expires after 10 minutes.
        </p>
        <form
          onSubmit={(e) => {
            e.preventDefault();
            const t = parseToken(pasted);
            if (!t) {
              setError("That is not a sign-in link. Run: fartex login-link");
              return;
            }
            setPasted("");
            signIn(t);
          }}
        >
          <label htmlFor="link">Sign-in link</label>
          <input id="link" className="field" type="password" autoComplete="off" spellCheck={false} value={pasted} onChange={(e) => setPasted(e.target.value)} />
          <button type="submit" className="btn primary" disabled={busy || pasted.trim() === ""}>
            Sign in
          </button>
        </form>
      </div>
    </main>
  );
}
