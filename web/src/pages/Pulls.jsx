import { useEffect, useState } from "react";
import { getJSON, repoPath } from "../api.js";
import Alert from "../ui/Alert.jsx";
import Link from "../ui/Link.jsx";
import Loading from "../ui/Loading.jsx";
import Table from "../ui/Table.jsx";

// The list of pull requests. One pull request is pages/review/ReviewPage.jsx.
// Closing, reopening and merging are done with the forge pr commands and the API.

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

