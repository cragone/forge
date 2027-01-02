import { useEffect, useRef, useState } from "react";
import { sendJSON } from "../api.js";
import { navigate } from "../router.js";
import { authMode } from "../session.js";
import Alert from "../ui/Alert.jsx";
import Button from "../ui/Button.jsx";

// returnPath is the page to open after sign-in: the rd query parameter, if it
// is a path on this site, or the front page.
function returnPath() {
  const rd = new URLSearchParams(window.location.search).get("rd");
  if (!rd) return "/";
  try {
    const url = new URL(rd, window.location.origin);
    if (url.origin !== window.location.origin || /^\/login\/?$/.test(url.pathname)) return "/";
    return url.pathname + url.search;
  } catch {
    return "/";
  }
}

// Login opens the browser session. With an external login, the person is
// already signed in at the login gate, and the server reads their identity
// from that check, so nothing is typed here. With forge's own login, the page
// asks for a user name and password.
export default function Login({ onSignedIn }) {
  const [mode, setMode] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(true);
  const [user, setUser] = useState("");
  const [password, setPassword] = useState("");
  const started = useRef(false);

  const signIn = async (body) => {
    setBusy(true);
    setError("");
    try {
      await sendJSON("POST", "/api/session", body);
      onSignedIn();
      navigate(returnPath());
    } catch (err) {
      setError(err.message);
      setPassword("");
    } finally {
      setBusy(false);
    }
  };

  const start = async () => {
    setBusy(true);
    setError("");
    try {
      const m = await authMode();
      setMode(m);
      if (m === "forge") setBusy(false);
      else await signIn({});
    } catch (err) {
      setError(err.message);
      setBusy(false);
    }
  };

  useEffect(() => {
    if (started.current) return;
    started.current = true;
    start();
    // Runs once when the page opens.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  return (
    <section aria-labelledby="login-heading" className="max-w-md mx-auto">
      <h2 id="login-heading" className="text-xl font-semibold my-4">Sign in</h2>
      {mode === "forge" && (
        <form
          className="grid gap-3"
          onSubmit={(e) => {
            e.preventDefault();
            signIn({ user, password });
          }}
        >
          <label className="grid gap-1 text-sm">
            User name
            <input
              className="input w-full"
              value={user}
              onChange={(e) => setUser(e.target.value)}
              required
              autoFocus
              autoCapitalize="none"
              spellCheck={false}
              autoComplete="username"
            />
          </label>
          <label className="grid gap-1 text-sm">
            Password
            <input
              className="input w-full"
              type="password"
              value={password}
              onChange={(e) => setPassword(e.target.value)}
              required
              autoComplete="current-password"
            />
          </label>
          <div>
            <Button variant="primary" type="submit" disabled={busy || !user || !password}>
              Sign in
            </Button>
          </div>
        </form>
      )}
      {busy && <p className="text-sm mt-3">Signing you in...</p>}
      {error && <div className="mt-3"><Alert>{error}</Alert></div>}
      {!busy && error && mode !== "forge" && (
        <div className="mt-3">
          <Button variant="primary" type="button" onClick={start}>
            Try again
          </Button>
        </div>
      )}
    </section>
  );
}
