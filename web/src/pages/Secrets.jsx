import { useEffect, useState } from "react";
import { ApiError, getJSON, repoPath, sendJSON } from "../api.js";
import Alert from "../ui/Alert.jsx";
import Button from "../ui/Button.jsx";
import Loading from "../ui/Loading.jsx";
import Table from "../ui/Table.jsx";

// Secrets lists a repo's secret names. Members see names and timestamps. The
// owner can also reveal a value, copy it, set or rotate it, and delete it.
// Each reveal or copy is an audited read on the server. Values stay in this
// page's memory only, and are cleared when the page is left.
export default function Secrets({ name, session }) {
  const [list, setList] = useState(null);
  const [error, setError] = useState("");
  const [reload, setReload] = useState(0);

  useEffect(() => {
    let live = true;
    setList(null);
    setError("");
    getJSON(repoPath(name, "secrets"))
      .then((data) => live && setList(data))
      .catch((e) => live && setError(loadMessage(e)));
    return () => {
      live = false;
    };
  }, [name, reload]);

  if (error) return <Alert>{error}</Alert>;
  if (!list) return <Loading label="Loading secrets" />;

  return (
    <section aria-labelledby="secrets-heading">
      <h2 id="secrets-heading" className="text-lg font-semibold my-2">Secrets</h2>
      <p className="text-sm opacity-70 mb-4">
        Deploy tokens and API keys for this repo. Only the owner can see or change values.
      </p>
      {list.owner ? (
        <OwnerSecrets name={name} list={list} session={session} onChanged={() => setReload((n) => n + 1)} />
      ) : (
        <Table
          columns={[
            { header: "Name", cell: (s) => <code>{s.name}</code> },
            { header: "Created", cell: (s) => s.created_at },
            { header: "Updated", cell: (s) => s.updated_at },
          ]}
          rows={list.secrets}
          rowKey={(s) => s.name}
          empty="No secrets."
        />
      )}
    </section>
  );
}

function loadMessage(e) {
  if (e instanceof ApiError && e.status === 401) return "Sign in to see this repo's secrets.";
  if (e instanceof ApiError && e.status === 403) return "Only the repo owner and members can see secrets.";
  return e.message;
}

// OwnerSecrets is the owner's view: the table with row actions, and the form
// that sets or rotates a value.
function OwnerSecrets({ name, list, session, onChanged }) {
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");
  const [draftName, setDraftName] = useState("");
  const [draftValue, setDraftValue] = useState("");
  const [busy, setBusy] = useState(false);
  const [revealed, setRevealed] = useState({});
  const [confirming, setConfirming] = useState("");

  const csrf = session ? session.csrf_token : "";
  const path = (secret, rest) => repoPath(name, `secrets/${encodeURIComponent(secret)}${rest}`);

  // fetchValue reads one value. It is an audited owner read on the server.
  const fetchValue = async (secret) => {
    const data = await getJSON(path(secret, "/value"));
    return data.value;
  };

  const reveal = async (secret) => {
    setError("");
    try {
      const value = await fetchValue(secret);
      setRevealed((r) => ({ ...r, [secret]: value }));
    } catch (e) {
      setError(e.message);
    }
  };

  const hide = (secret) => setRevealed((r) => {
    const next = { ...r };
    delete next[secret];
    return next;
  });

  const copy = async (secret) => {
    setError("");
    setNotice("");
    try {
      const value = revealed[secret] ?? (await fetchValue(secret));
      await navigator.clipboard.writeText(value);
      setNotice(`Copied ${secret}.`);
    } catch (e) {
      setError(e.message || "Could not copy to the clipboard.");
    }
  };

  const save = async (e) => {
    e.preventDefault();
    setBusy(true);
    setError("");
    setNotice("");
    const secret = draftName.trim();
    try {
      const made = await sendJSON("PUT", path(secret, ""), { value: draftValue }, csrf);
      setDraftValue("");
      setNotice(`${made.name} ${made.action === "created" ? "set" : "rotated"}.`);
      hide(secret);
      onChanged();
    } catch (err) {
      setError(err.message);
    } finally {
      setBusy(false);
    }
  };

  const remove = async (secret) => {
    setError("");
    setNotice("");
    try {
      await sendJSON("DELETE", path(secret, ""), undefined, csrf);
      setConfirming("");
      hide(secret);
      setNotice(`${secret} deleted.`);
      onChanged();
    } catch (err) {
      setError(err.message);
    }
  };

  const columns = [
    { header: "Name", cell: (s) => <code>{s.name}</code> },
    { header: "Updated", cell: (s) => s.updated_at },
    {
      header: "Value",
      cell: (s) =>
        s.name in revealed ? (
          <code className="break-all">{revealed[s.name]}</code>
        ) : (
          <span className="opacity-60">hidden</span>
        ),
    },
    {
      header: "Actions",
      cell: (s) => (
        <div className="flex flex-wrap gap-1">
          {s.name in revealed ? (
            <Button onClick={() => hide(s.name)}>Hide</Button>
          ) : (
            <Button onClick={() => reveal(s.name)}>Reveal</Button>
          )}
          <Button onClick={() => copy(s.name)}>Copy</Button>
          <Button onClick={() => setDraftName(s.name)}>Rotate</Button>
          {confirming === s.name ? (
            <Button variant="primary" onClick={() => remove(s.name)}>Confirm delete</Button>
          ) : (
            <Button onClick={() => setConfirming(s.name)}>Delete</Button>
          )}
        </div>
      ),
    },
  ];

  return (
    <div>
      {error && <Alert>{error}</Alert>}
      {notice && <Alert kind="info">{notice}</Alert>}
      <Table columns={columns} rows={list.secrets} rowKey={(s) => s.name} empty="No secrets yet." />

      <form onSubmit={save} className="mt-6 grid gap-3 max-w-lg" aria-label="Set or rotate a secret">
        <h3 className="font-semibold">Set or rotate</h3>
        <label className="grid gap-1 text-sm">
          Name
          <input
            className="input input-sm font-mono"
            value={draftName}
            onChange={(e) => setDraftName(e.target.value)}
            pattern="[A-Za-z_][A-Za-z0-9_]{0,63}"
            required
            autoComplete="off"
          />
        </label>
        <label className="grid gap-1 text-sm">
          Value
          <input
            className="input input-sm font-mono"
            type="password"
            value={draftValue}
            onChange={(e) => setDraftValue(e.target.value)}
            required
            autoComplete="new-password"
          />
        </label>
        <div>
          <Button variant="primary" type="submit" disabled={busy || !draftName || !draftValue}>
            Save secret
          </Button>
        </div>
      </form>
    </div>
  );
}
