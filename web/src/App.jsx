import { usePathname } from "./router.js";
import Link from "./ui/Link.jsx";
import RepoList from "./pages/RepoList.jsx";
import Repo from "./pages/Repo.jsx";

// route maps a URL path to a page. Repo names never contain "/", so the
// name is the first segment after /r/.
function route(path) {
  let m = path.match(/^\/r\/([^/]+)\/commits\/?$/);
  if (m) return { page: "repo", name: decodeURIComponent(m[1]), view: "commits", path: "" };
  m = path.match(/^\/r\/([^/]+)\/board\/?$/);
  if (m) return { page: "repo", name: decodeURIComponent(m[1]), view: "board", path: "" };
  m = path.match(/^\/r\/([^/]+)(?:\/(tree|blob)(?:\/(.+))?)?\/?$/);
  if (m) {
    const view = m[2] || "tree";
    const file = m[3] ? decodeURIComponent(m[3]) : "";
    return { page: "repo", name: decodeURIComponent(m[1]), view, path: file.replace(/\/+$/, "") };
  }
  return { page: "list" };
}

export default function App() {
  const path = usePathname();
  const r = route(path);
  return (
    <div className="min-h-screen bg-base-100">
      <header className="navbar bg-base-200 px-4">
        <Link to="/" className="text-lg font-semibold no-underline">
          forge
        </Link>
      </header>
      <main className="max-w-5xl mx-auto p-4">
        {r.page === "list" && <RepoList />}
        {r.page === "repo" && <Repo name={r.name} view={r.view} path={r.path} />}
      </main>
    </div>
  );
}
