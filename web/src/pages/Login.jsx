import { useEffect, useRef, useState } from "react";
import { sendJSON } from "../api.js";
import { navigate } from "../router.js";
import Alert from "../ui/Alert.jsx";
import Button from "../ui/Button.jsx";

// Login opens the browser session for the person already signed in at the
// login gate. The server reads their login-gate identity from that
// gate check, so no token is typed or sent from the page. An identity that no
// admin has linked gets a message to ask an admin.
export default function Login({ onSignedIn }) {
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const started = useRef(false);

  const signIn = async () => {
    setBusy(true);
    setError("");
    try {
      await sendJSON("POST", "/api/session", {});
      onSignedIn();
      navigate("/");
    } catch (err) {
      setError(err.message);
    } finally {
      setBusy(false);
    }
  };

  useEffect(() => {
    if (started.current) return;
    started.current = true;
    signIn();
    // Runs once when the page opens.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  return (
    <section aria-labelledby="login-heading" className="max-w-md mx-auto">
      <h2 id="login-heading" className="text-xl font-semibold my-4">Sign in</h2>
      {busy && <p className="text-sm">Signing you in...</p>}
      {error && <Alert>{error}</Alert>}
      {!busy && error && (
        <div className="mt-3">
          <Button variant="primary" type="button" onClick={signIn}>
            Try again
          </Button>
        </div>
      )}
    </section>
  );
}
