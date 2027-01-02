import { useState } from "react";
import { sendJSON } from "../api.js";
import Alert from "../ui/Alert.jsx";
import Button from "../ui/Button.jsx";

// PasswordForm replaces a user's password. current is the password they just
// signed in with. Without it, the form asks. The server ends the user's other
// sessions and signs this browser in again.
export default function PasswordForm({ user, current, onDone }) {
  const [old, setOld] = useState("");
  const [next, setNext] = useState("");
  const [again, setAgain] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);

  const submit = async (e) => {
    e.preventDefault();
    setError("");
    if (next !== again) {
      setError("The new passwords do not match.");
      return;
    }
    setBusy(true);
    try {
      await sendJSON("POST", "/api/session/password", { user, password: current ?? old, new_password: next });
      setOld("");
      setNext("");
      setAgain("");
      onDone();
    } catch (err) {
      setError(err.message);
    } finally {
      setBusy(false);
    }
  };

  const field = (label, value, set, autoComplete, autoFocus = false) => (
    <label className="grid gap-1 text-sm">
      {label}
      <input
        className="input w-full"
        type="password"
        value={value}
        onChange={(e) => set(e.target.value)}
        required
        autoFocus={autoFocus}
        autoComplete={autoComplete}
      />
    </label>
  );

  return (
    <form className="grid gap-3" onSubmit={submit}>
      {/* Tells a password manager which account this is for. */}
      <input type="text" value={user} readOnly hidden autoComplete="username" />
      {current === undefined && field("Current password", old, setOld, "current-password", true)}
      {field("New password (at least 12 characters)", next, setNext, "new-password", current !== undefined)}
      {field("New password again", again, setAgain, "new-password")}
      <div>
        <Button variant="primary" type="submit" disabled={busy || !next || !again}>
          Change password
        </Button>
      </div>
      {error && <Alert>{error}</Alert>}
    </form>
  );
}
