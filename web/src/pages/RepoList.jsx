import { useEffect, useState } from "react";
import { getJSON } from "../api.js";
import Alert from "../ui/Alert.jsx";
import Link from "../ui/Link.jsx";
import Loading from "../ui/Loading.jsx";
import Table from "../ui/Table.jsx";

export default function RepoList({ signedIn }) {
  const [repos, setRepos] = useState(null);
  const [error, setError] = useState("");

  useEffect(() => {
    getJSON("/api/repos").then(setRepos).catch((e) => setError(e.message));
  }, []);

  return (
    <section>
      <h1 className="text-2xl font-semibold mb-4">Repositories</h1>
      {error && <Alert>{error}</Alert>}
      {!error && repos === null && <Loading label="Loading repositories" />}
      {repos && (
        <Table
          rowKey={(r) => r.ID}
          empty={signedIn ? "No repositories yet." : "No public repositories. Sign in to see private ones."}
          columns={[
            { header: "Name", cell: (r) => <Link to={`/r/${encodeURIComponent(r.Name)}`}>{r.Name}</Link> },
            { header: "Created", cell: (r) => new Date(r.CreatedAt).toLocaleDateString() },
          ]}
          rows={repos}
        />
      )}
    </section>
  );
}
