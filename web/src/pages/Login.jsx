import { useState } from "react";
import { sendJSON } from "../api.js";
import { navigate } from "../router.js";
import Alert from "../ui/Alert.jsx";
import Button from "../ui/Button.jsx";

// Login signs the browser in with a forge access token. The token is sent once,
// in the body of this request, and is not kept in the page after submit.
export default function Login({ onSignedIn }) {
  const [token, setToken] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);

  const submit = async (e) => {
    e.preventDefault();
    setBusy(true);
    setError("");
    try {
      await sendJSON("POST", "/api/session", { token: token.trim() });
      setToken("");
      onSignedIn();
      navigate("/");
    } catch (err) {
      setError(err.message);
    } finally {
      setBusy(false);
    }
  };

  return (
    <section aria-labelledby="login-heading" className="max-w-md mx-auto">
      <h2 id="login-heading" className="text-xl font-semibold my-4">Sign in</h2>
      <form onSubmit={submit} className="flex flex-col gap-3">
        <label htmlFor="login-token" className="font-medium">Access token</label>
        <input
          id="login-token"
          type="password"
          autoComplete="off"
          required
          value={token}
          onChange={(e) => setToken(e.target.value)}
          className="input input-bordered w-full font-mono"
        />
        <div>
          <Button variant="primary" type="submit" disabled={busy || token.trim() === ""}>
            Sign in
          </Button>
        </div>
      </form>
      {error && <Alert>{error}</Alert>}
    </section>
  );
}
