import { useEffect, useState } from "react";
import { getJSON, sendJSON } from "./api.js";

// useSession loads who is signed in. It is null when nobody is, and the page
// still works for anonymous readers. csrf is the token state-changing requests
// need; it is held in memory only.
export function useSession() {
  const [session, setSession] = useState(null);
  const [loaded, setLoaded] = useState(false);
  const [version, setVersion] = useState(0);

  useEffect(() => {
    let live = true;
    getJSON("/api/session")
      .then((s) => live && setSession(s))
      .catch(() => live && setSession(null))
      .finally(() => live && setLoaded(true));
    return () => {
      live = false;
    };
  }, [version]);

  return { session, loaded, refresh: () => setVersion((v) => v + 1) };
}

// authMode says which login the server uses: "external" or "forge".
export async function authMode() {
  return (await getJSON("/api/auth")).mode;
}

// useAuthMode is authMode as a hook. It is "" until the server has answered.
export function useAuthMode() {
  const [mode, setMode] = useState("");
  useEffect(() => {
    let live = true;
    authMode()
      .then((m) => live && setMode(m))
      .catch(() => {});
    return () => {
      live = false;
    };
  }, []);
  return mode;
}

// signOut ends the browser session on the server.
export function signOut(csrf) {
  return sendJSON("POST", "/api/session/logout", undefined, csrf);
}
