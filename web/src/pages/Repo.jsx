import { useEffect, useState } from "react";
import { getJSON, getText, repoPath } from "../api.js";
import Alert from "../ui/Alert.jsx";
import Board from "./Board.jsx";
import Breadcrumbs from "../ui/Breadcrumbs.jsx";
import CodeView from "../ui/CodeView.jsx";
import FileIcon from "../ui/FileIcon.jsx";
import ImageView from "../ui/ImageView.jsx";
import Link from "../ui/Link.jsx";
import Loading from "../ui/Loading.jsx";
import RepoNotifications from "./RepoNotifications.jsx";
import Panel from "../ui/Panel.jsx";
import Table from "../ui/Table.jsx";
import { PullList } from "./Pulls.jsx";
import ReviewPage from "./review/ReviewPage.jsx";
import Runners from "./Runners.jsx";
import Secrets from "./Secrets.jsx";

// Repo shows one repository: its tree or file at a path, or its commit log.
// view is "tree", "blob", "commits", "board", "pulls", "pull", "runners", "secrets" or
// "notifications". path is the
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
        <Link className="tab" to={`/r/${encodeURIComponent(name)}/notifications`}>Notifications</Link>
      </nav>
      {view === "commits" && <CommitLog name={name} />}
      {view === "tree" && <Tree name={name} path={path} />}
      {view === "blob" && !isImage(path) && <Blob name={name} path={path} />}
      {view === "blob" && isImage(path) && <ImageFile name={name} path={path} />}
      {view === "board" && <Board name={name} />}
      {view === "pulls" && <PullList name={name} />}
      {view === "pull" && <ReviewPage key={`${name}/${path}`} name={name} number={path} session={session} />}
      {view === "runners" && <Runners name={name} />}
      {view === "secrets" && <Secrets name={name} session={session} />}
      {view === "notifications" && <RepoNotifications name={name} session={session} />}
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

// parentLink is the folder that holds path.
function parentLink(base, path) {
  const cut = path.lastIndexOf("/");
  return cut < 0 ? base : fileLink(base, "tree", path.slice(0, cut));
}

// crumbs is the path bar: the repository, each folder, then the current entry.
function crumbs(name, path) {
  const base = `/r/${encodeURIComponent(name)}`;
  const parts = path ? path.split("/") : [];
  return [
    { label: name, to: base },
    ...parts.map((label, i) => ({ label, to: fileLink(base, "tree", parts.slice(0, i + 1).join("/")) })),
  ];
}

// useLoad runs load for a repo path. An answer is only used while its path is
// still the current one, so a slow folder never replaces a newer one.
function useLoad(load, name, path) {
  const key = `${name}/${path}`;
  const [result, setResult] = useState({});

  useEffect(() => {
    let current = true;
    setResult({});
    load()
      .then((data) => current && setResult({ key, data }))
      .catch((e) => current && setResult({ key, error: e.message }));
    return () => {
      current = false;
    };
  }, [key]);

  return result.key === key ? result : {};
}

// Folders sort before files, then by name.
function byKindThenName(a, b) {
  if (a.type !== b.type) return a.type === "tree" ? -1 : 1;
  return a.name.localeCompare(b.name);
}

function count(n, word) {
  return `${n} ${word}${n === 1 ? "" : "s"}`;
}

function Tree({ name, path }) {
  const { data, error } = useLoad(() => getJSON(repoPath(name, "tree", path ? { path } : null)), name, path);
  const base = `/r/${encodeURIComponent(name)}`;
  const entries = data && [...data].sort(byKindThenName);
  const folders = entries ? entries.filter((e) => e.type === "tree").length : 0;

  const rows = entries && [
    ...(path ? [{ name: "..", type: "tree", to: parentLink(base, path) }] : []),
    ...entries.map((e) => ({ ...e, to: fileLink(base, e.type === "tree" ? "tree" : "blob", joinPath(path, e.name)) })),
  ];

  return (
    <Panel
      header={
        <>
          <Breadcrumbs items={crumbs(name, path)} />
          {entries && (
            <span className="text-sm opacity-70">
              {count(folders, "folder")}, {count(entries.length - folders, "file")}
            </span>
          )}
        </>
      }
    >
      <div className="px-1">
        {error && <Alert>{error}</Alert>}
        {!error && !rows && <Loading />}
        {rows && (
          <Table
            hover
            rowKey={(e) => e.name}
            empty="This folder is empty."
            columns={[
              {
                header: "Name",
                cell: (e) => (
                  <Link to={e.to} className="link-hover flex items-center gap-2 font-mono">
                    <FileIcon folder={e.type === "tree"} />
                    <span className="break-all">
                      {e.name}
                      {e.type === "tree" && e.name !== ".." ? "/" : ""}
                    </span>
                  </Link>
                ),
              },
            ]}
            rows={rows}
          />
        )}
      </div>
    </Panel>
  );
}

// isImage picks files to show as pictures. The server decides the real type
// from the content.
function isImage(path) {
  return /\.(png|jpe?g|gif|webp|bmp|ico)$/i.test(path);
}

function ImageFile({ name, path }) {
  const base = `/r/${encodeURIComponent(name)}`;
  const src = repoPath(name, "raw", { path });
  return (
    <Panel
      header={
        <>
          <Breadcrumbs items={crumbs(name, path)} />
          <Link to={parentLink(base, path)} className="text-sm">Back to folder</Link>
        </>
      }
    >
      <ImageView key={src} src={src} alt={path} />
    </Panel>
  );
}

function Blob({ name, path }) {
  const { data: text, error } = useLoad(() => getText(repoPath(name, "blob", { path })), name, path);
  const base = `/r/${encodeURIComponent(name)}`;
  const loaded = text !== undefined;
  // A NUL byte means this is not text worth printing.
  const binary = loaded && text.includes("\0");
  // A final newline ends the last line. It does not start another one.
  const lines = loaded && !binary && text !== "" ? text.replace(/\n$/, "").split("\n") : [];

  return (
    <Panel
      header={
        <>
          <Breadcrumbs items={crumbs(name, path)} />
          <span className="flex items-center gap-3 text-sm">
            {loaded && !binary && <span className="opacity-70">{count(lines.length, "line")}</span>}
            <Link to={parentLink(base, path)}>Back to folder</Link>
          </span>
        </>
      }
    >
      {error && <div className="px-3"><Alert>{error}</Alert></div>}
      {!error && !loaded && <div className="p-3"><Loading label="Loading file" /></div>}
      {binary && <p className="p-3 opacity-70">Binary file not shown.</p>}
      {loaded && text === "" && <p className="p-3 opacity-70">This file is empty.</p>}
      {lines.length > 0 && <CodeView lines={lines} />}
    </Panel>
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
