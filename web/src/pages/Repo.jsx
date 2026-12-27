import { useEffect, useState } from "react";
import { getJSON, getText, repoPath } from "../api.js";
import Alert from "../ui/Alert.jsx";
import Board from "./Board.jsx";
import Link from "../ui/Link.jsx";
import Loading from "../ui/Loading.jsx";
import Table from "../ui/Table.jsx";
import { PullList, PullView } from "./Pulls.jsx";
import Runners from "./Runners.jsx";
import Secrets from "./Secrets.jsx";

// Repo shows one repository: its tree or file at a path, or its commit log.
// view is "tree", "blob", "commits", "board", "pulls", "pull", "runners" or "secrets". path is the
// file or folder path, or the pull request number for view "pull".
export default function Repo({ name, view, path, session }) {
  return (
    <section>
      <h1 className="text-2xl font-semibold">
        <Link to="/">Repositories</Link> / {name}
      </h1>
      <nav className="tabs tabs-border my-4" aria-label="Repository">
        <Link className="tab" to={`/r/${encodeURIComponent(name)}`}>Files</Link>
        <Link className="tab" to={`/r/${encodeURIComponent(name)}/commits`}>Commits</Link>
        <Link className="tab" to={`/r/${encodeURIComponent(name)}/board`}>Board</Link>
        <Link className="tab" to={`/r/${encodeURIComponent(name)}/pulls`}>Pull requests</Link>
        <Link className="tab" to={`/r/${encodeURIComponent(name)}/runners`}>Runners</Link>
        <Link className="tab" to={`/r/${encodeURIComponent(name)}/secrets`}>Secrets</Link>
      </nav>
      {view === "commits" && <CommitLog name={name} />}
      {view === "tree" && <Tree name={name} path={path} />}
      {view === "blob" && <Blob name={name} path={path} />}
      {view === "board" && <Board name={name} />}
      {view === "pulls" && <PullList name={name} />}
      {view === "pull" && <PullView name={name} number={path} />}
      {view === "runners" && <Runners name={name} />}
      {view === "secrets" && <Secrets name={name} session={session} />}
    </section>
  );
}

// fileLink builds /r/<name>/<kind>/<path> with each path segment escaped.
function fileLink(base, kind, path) {
  return `${base}/${kind}/${path.split("/").map(encodeURIComponent).join("/")}`;
}

function joinPath(path, child) {
  return path ? `${path}/${child}` : child;
}

function Tree({ name, path }) {
  const [entries, setEntries] = useState(null);
  const [error, setError] = useState("");

  useEffect(() => {
    setEntries(null);
    setError("");
    getJSON(repoPath(name, "tree", path ? { path } : null))
      .then(setEntries)
      .catch((e) => setError(e.message));
  }, [name, path]);

  const base = `/r/${encodeURIComponent(name)}`;
  const parent = path.includes("/") ? path.slice(0, path.lastIndexOf("/")) : "";

  return (
    <div>
      {path && (
        <p className="mb-2">
          <Link to={parent ? fileLink(base, "tree", parent) : base}>..</Link> / {path}
        </p>
      )}
      {error && <Alert>{error}</Alert>}
      {!error && entries === null && <Loading />}
      {entries && (
        <Table
          rowKey={(e) => e.name}
          empty="This folder is empty."
          columns={[
            {
              header: "Name",
              cell: (e) => {
                const child = joinPath(path, e.name);
                const kind = e.type === "tree" ? "tree" : "blob";
                return <Link to={fileLink(base, kind, child)}>{e.name}{e.type === "tree" ? "/" : ""}</Link>;
              },
            },
          ]}
          rows={entries}
        />
      )}
    </div>
  );
}

function Blob({ name, path }) {
  const [text, setText] = useState(null);
  const [error, setError] = useState("");

  useEffect(() => {
    setText(null);
    setError("");
    getText(repoPath(name, "blob", { path }))
      .then(setText)
      .catch((e) => setError(e.message));
  }, [name, path]);

  const base = `/r/${encodeURIComponent(name)}`;
  const parent = path.includes("/") ? path.slice(0, path.lastIndexOf("/")) : "";

  return (
    <div>
      <p className="mb-2">
        <Link to={parent ? fileLink(base, "tree", parent) : base}>..</Link> / {path}
      </p>
      {error && <Alert>{error}</Alert>}
      {!error && text === null && <Loading label="Loading file" />}
      {text !== null && (
        <pre className="bg-base-200 p-4 rounded-box overflow-x-auto text-sm">
          <code>{text}</code>
        </pre>
      )}
    </div>
  );
}

function CommitLog({ name }) {
  const [commits, setCommits] = useState(null);
  const [error, setError] = useState("");

  useEffect(() => {
    getJSON(repoPath(name, "commits"))
      .then(setCommits)
      .catch((e) => setError(e.message));
  }, [name]);

  return (
    <div>
      {error && <Alert>{error}</Alert>}
      {!error && commits === null && <Loading label="Loading commits" />}
      {commits && (
        <Table
          rowKey={(c) => c.hash}
          empty="No commits yet."
          columns={[
            { header: "Commit", cell: (c) => <code>{c.hash.slice(0, 8)}</code> },
            { header: "Subject", cell: (c) => c.subject },
            { header: "Author", cell: (c) => c.author },
            { header: "Date", cell: (c) => new Date(c.time * 1000).toLocaleString() },
          ]}
          rows={commits}
        />
      )}
    </div>
  );
}
