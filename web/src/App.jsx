import { useState } from "react";
import { navigate, usePathname } from "./router.js";
import Link from "./ui/Link.jsx";
import Button from "./ui/Button.jsx";
import Alert from "./ui/Alert.jsx";
import RepoList from "./pages/RepoList.jsx";
import Repo from "./pages/Repo.jsx";
import Login from "./pages/Login.jsx";
import Password from "./pages/Password.jsx";
import Notifications from "./pages/Notifications.jsx";
import { signOut, useAuthMode, useSession } from "./session.js";

// Header shows who is signed in, with sign out, or a sign-in link.
function Account({ session, mode, refresh }) {
  const [error, setError] = useState("");
  if (!session) {
    return <Link to="/login">Sign in</Link>;
  }
  const out = async () => {
    setError("");
    try {
      await signOut(session.csrf_token);
      refresh();
      // With forge's own login nothing else is readable once signed out.
      if (mode === "forge") navigate("/login");
    } catch (e) {
      setError(e.message);
    }
  };
  return (
    <div className="flex items-center gap-2">
      <Link to="/notifications" className="text-sm">Notifications</Link>
      {mode === "forge" && <Link to="/password" className="text-sm">Change password</Link>}
      <span className="font-mono text-sm">{session.user}</span>
      <Button onClick={out}>Sign out</Button>
      {error && <Alert>{error}</Alert>}
    </div>
  );
}

// route maps a URL path to a page. Repo names never contain "/", so the
// name is the first segment after /r/.
function route(path) {
  let m = path.match(/^\/r\/([^/]+)\/commits\/?$/);
  if (m) return { page: "repo", name: decodeURIComponent(m[1]), view: "commits", path: "" };
  m = path.match(/^\/r\/([^/]+)\/board\/?$/);
  if (m) return { page: "repo", name: decodeURIComponent(m[1]), view: "board", path: "" };
  m = path.match(/^\/r\/([^/]+)\/pulls\/?$/);
  if (m) return { page: "repo", name: decodeURIComponent(m[1]), view: "pulls", path: "" };
  m = path.match(/^\/r\/([^/]+)\/secrets\/?$/);
  if (m) return { page: "repo", name: decodeURIComponent(m[1]), view: "secrets", path: "" };
  m = path.match(/^\/r\/([^/]+)\/pulls\/(\d+)\/?$/);
  if (m) return { page: "repo", name: decodeURIComponent(m[1]), view: "pull", path: m[2] };
  m = path.match(/^\/r\/([^/]+)\/notifications\/?$/);
  if (m) return { page: "repo", name: decodeURIComponent(m[1]), view: "notifications", path: "" };
  m = path.match(/^\/r\/([^/]+)\/runners\/?$/);
  if (m) return { page: "repo", name: decodeURIComponent(m[1]), view: "runners", path: "" };
  m = path.match(/^\/r\/([^/]+)(?:\/(tree|blob)(?:\/(.+))?)?\/?$/);
  if (m) {
    const view = m[2] || "tree";
    const file = m[3] ? decodeURIComponent(m[3]) : "";
    return { page: "repo", name: decodeURIComponent(m[1]), view, path: file.replace(/\/+$/, "") };
  }
  if (/^\/notifications\/?$/.test(path)) return { page: "notifications" };
  if (/^\/login\/?$/.test(path)) return { page: "login" };
  if (/^\/password\/?$/.test(path)) return { page: "password" };
  return { page: "list" };
}

export default function App() {
  const path = usePathname();
  const r = route(path);
  const { session, refresh } = useSession();
  const mode = useAuthMode();
  return (
    <div className="min-h-screen bg-base-100">
      <header className="navbar bg-base-200 px-4 justify-between">
        <Link to="/" className="text-lg font-semibold no-underline">
          forge
        </Link>
        <Account session={session} mode={mode} refresh={refresh} />
      </header>
      {/* The board and diffs need the whole window; other pages read better narrow. */}
      <main className={r.view === "board" ? "p-4 lg:px-6" : r.view === "pull" ? "p-2 sm:p-4 lg:px-6" : "max-w-5xl mx-auto p-4"}>
        {r.page === "list" && <RepoList key={session?.user ?? ""} signedIn={!!session} />}
        {r.page === "repo" && <Repo name={r.name} view={r.view} path={r.path} session={session} />}
        {r.page === "notifications" && <Notifications session={session} />}
        {r.page === "password" && <Password session={session} mode={mode} onChanged={refresh} />}
        {r.page === "login" && <Login onSignedIn={refresh} />}
      </main>
    </div>
  );
}
