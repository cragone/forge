import { useState } from "react";
import PasswordForm from "./PasswordForm.jsx";

// Password is where a signed-in user changes their password. It is only for
// forge's own login: an external provider keeps its own passwords.
export default function Password({ session, mode, onChanged }) {
  const [done, setDone] = useState(false);
  if (!session || mode !== "forge") {
    return <p className="text-sm">{mode === "external" ? "Your login provider manages your password." : "Sign in to change your password."}</p>;
  }
  return (
    <section aria-labelledby="password-heading" className="max-w-md mx-auto">
      <h2 id="password-heading" className="text-xl font-semibold my-4">Change password</h2>
      {done ? (
        <p role="status" className="text-sm">Password changed. Your other browsers are signed out.</p>
      ) : (
        <PasswordForm
          user={session.user}
          onDone={() => {
            setDone(true);
            onChanged();
          }}
        />
      )}
    </section>
  );
}
