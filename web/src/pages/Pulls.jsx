import { useEffect, useState } from "react";
import { getJSON, repoPath } from "../api.js";
import Alert from "../ui/Alert.jsx";
import Link from "../ui/Link.jsx";
import Loading from "../ui/Loading.jsx";
import Table from "../ui/Table.jsx";

// The pull request pages are read-only for now. Closing, reopening, merging and
// commenting are done with the forge pr commands and the API.

// PullList shows a repo's pull requests, open ones by default.
export function PullList({ name }) {
  const [pulls, setPulls] = useState(null);
  const [error, setError] = useState("");
  const [state, setState] = useState("open");

  useEffect(() => {
    let live = true;
    setPulls(null);
    setError("");
    getJSON(repoPath(name, "pulls", { state }))
      .then((page) => live && setPulls(page.pulls))
      .catch((e) => live && setError(e.message));
    return () => {
      live = false;
    };
  }, [name, state]);

  const base = `/r/${encodeURIComponent(name)}/pulls`;
  return (
    <section aria-labelledby="pulls-heading">
      <div className="flex flex-wrap items-center gap-2 my-4">
        <h2 id="pulls-heading" className="text-xl font-semibold mr-auto">Pull requests</h2>
        <select
          aria-label="Pull request state"
          className="select select-sm"
          value={state}
          onChange={(e) => setState(e.target.value)}
        >
          <option value="open">Open</option>
          <option value="closed">Closed</option>
          <option value="merged">Merged</option>
          <option value="all">All</option>
        </select>
      </div>
      {error && <Alert>{error}</Alert>}
      {!error && pulls === null && <Loading />}
      {pulls && (
        <Table
          rowKey={(p) => p.number}
          empty="No pull requests here."
          columns={[
            {
              header: "Pull request",
              cell: (p) => <Link to={`${base}/${p.number}`}>#{p.number} {p.title}</Link>,
            },
            { header: "State", cell: (p) => p.state },
            { header: "Branches", cell: (p) => <span className="font-mono text-sm">{p.head} → {p.base}</span> },
            { header: "Author", cell: (p) => p.author },
          ]}
          rows={pulls}
        />
      )}
    </section>
  );
}

// PullView shows one pull request: its details, its diff and its comments.
export function PullView({ name, number }) {
  const [pull, setPull] = useState(null);
  const [diff, setDiff] = useState(null);
  const [comments, setComments] = useState(null);
  const [error, setError] = useState("");

  useEffect(() => {
    let live = true;
    setPull(null);
    setDiff(null);
    setComments(null);
    setError("");
    Promise.all([
      getJSON(repoPath(name, `pulls/${encodeURIComponent(number)}`)),
      getJSON(repoPath(name, `pulls/${encodeURIComponent(number)}/diff`)),
      getJSON(repoPath(name, `pulls/${encodeURIComponent(number)}/comments`)),
    ])
      .then(([p, d, c]) => {
        if (!live) return;
        setPull(p);
        setDiff(d);
        setComments(c);
      })
      .catch((e) => live && setError(e.message));
    return () => {
      live = false;
    };
  }, [name, number]);

  const back = `/r/${encodeURIComponent(name)}/pulls`;
  return (
    <section aria-labelledby="pull-heading">
      <p className="mb-2">
        <Link to={back}>Pull requests</Link> / #{number}
      </p>
      {error && <Alert>{error}</Alert>}
      {!error && pull === null && <Loading />}
      {pull && (
        <>
          <h2 id="pull-heading" className="text-xl font-semibold my-2">
            {pull.title} <span className="badge badge-ghost align-middle">{pull.state}</span>
          </h2>
          <p className="font-mono text-sm mb-2">
            {pull.head} → {pull.base} · opened by {pull.author}
            {pull.merged_by && ` · merged by ${pull.merged_by}`}
          </p>
          {pull.body && <p className="whitespace-pre-wrap my-4">{pull.body}</p>}
        </>
      )}
      {diff && (
        <section aria-labelledby="diff-heading" className="my-6">
          <h3 id="diff-heading" className="font-semibold mb-2">Changes</h3>
          {diff.diff === "" ? (
            <p className="opacity-70">No changes.</p>
          ) : (
            <pre className="bg-base-200 p-4 rounded-box overflow-x-auto text-sm">
              <code>
                {diff.diff.split("\n").map((line, i) => (
                  <span key={i} className={diffLineClass(line)}>
                    {line}
                    {"\n"}
                  </span>
                ))}
              </code>
            </pre>
          )}
        </section>
      )}
      {comments && (
        <section aria-labelledby="comments-heading" className="my-6">
          <h3 id="comments-heading" className="font-semibold mb-2">Comments</h3>
          {comments.length === 0 && <p className="opacity-70">No comments yet.</p>}
          <ul className="flex flex-col gap-3">
            {comments.map((c) => (
              <li key={c.id} className="bg-base-200 rounded-box p-3">
                <p className="text-sm font-mono mb-1">{c.author}</p>
                <p className="whitespace-pre-wrap">{c.body}</p>
              </li>
            ))}
          </ul>
        </section>
      )}
    </section>
  );
}

// diffLineClass colors added and removed lines. The text itself is escaped by React.
function diffLineClass(line) {
  if (line.startsWith("+") && !line.startsWith("+++")) return "text-success";
  if (line.startsWith("-") && !line.startsWith("---")) return "text-error";
  return "";
}
