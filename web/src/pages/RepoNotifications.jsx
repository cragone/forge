import { useEffect, useState } from "react";
import { repoPath, sendJSON } from "../api.js";
import Alert from "../ui/Alert.jsx";
import Button from "../ui/Button.jsx";
import Link from "../ui/Link.jsx";
import Panel from "../ui/Panel.jsx";
import { useData } from "../ui/useData.js";

const choices = [
  ["status.failure", "A runner reports a failure"],
  ["status.success", "A runner reports a success"],
  ["card.due_soon", "A card's date is coming up"],
  ["card.overdue", "A card is overdue"],
  ["issue.opened", "An issue is opened"],
  ["issue.closed", "An issue is closed"],
  ["pull_request.opened", "A pull request is opened"],
  ["pull_request.merged", "A pull request is merged"],
  ["push", "Commits are pushed"],
];

// RepoNotifications sets what this repository notifies about: the user's own
// rule, and for the owner, runner report keys and card reminder timing.
export default function RepoNotifications({ name, session }) {
  if (!session) {
    return <p><Link to="/login">Sign in</Link> to set up notifications.</p>;
  }
  const csrf = session.csrf_token;
  return (
    <div className="grid gap-4">
      <NewRule name={name} csrf={csrf} />
      <ReportKeys name={name} csrf={csrf} />
      <Reminders name={name} csrf={csrf} />
    </div>
  );
}

function NewRule({ name, csrf }) {
  const [events, setEvents] = useState(["status.failure", "card.due_soon", "card.overdue"]);
  const [context, setContext] = useState("");
  const [message, setMessage] = useState(null);
  const toggle = (type) =>
    setEvents((list) => (list.includes(type) ? list.filter((t) => t !== type) : [...list, type]));
  const save = async (e) => {
    e.preventDefault();
    try {
      await sendJSON("POST", "/api/notify/rules", { repo: name, events, context: context.trim() }, csrf);
      setMessage({ kind: "info", text: "Rule added." });
    } catch (err) {
      setMessage({ kind: "error", text: err.message });
    }
  };

  return (
    <Panel header={<><h2 className="font-semibold">Notify me when</h2><Link to="/notifications" className="text-sm">Your devices and rules</Link></>}>
      <form onSubmit={save} className="p-3 grid gap-2">
        {message && <Alert kind={message.kind}>{message.text}</Alert>}
        <div className="grid gap-1 sm:grid-cols-2">
          {choices.map(([type, label]) => (
            <label key={type} className="flex items-center gap-2 text-sm">
              <input type="checkbox" className="checkbox checkbox-sm" checked={events.includes(type)} onChange={() => toggle(type)} />
              {label}
            </label>
          ))}
        </div>
        <label className="grid gap-1 text-sm max-w-xs">
          Only these runners (optional, such as deploy*)
          <input className="input input-sm font-mono" value={context} onChange={(e) => setContext(e.target.value)} />
        </label>
        <div>
          <Button variant="primary" type="submit" disabled={events.length === 0}>Add rule</Button>
        </div>
      </form>
    </Panel>
  );
}

function ReportKeys({ name, csrf }) {
  const { data, error, reload } = useData(repoPath(name, "report-keys"));
  const [keyName, setKeyName] = useState("");
  const [made, setMade] = useState("");
  const [failed, setFailed] = useState("");

  const run = async (action) => {
    setFailed("");
    try {
      await action();
      reload();
    } catch (e) {
      setFailed(e.message);
    }
  };
  const create = (e) => {
    e.preventDefault();
    run(async () => {
      const answer = await sendJSON("POST", repoPath(name, "report-keys"), { name: keyName.trim() }, csrf);
      setMade(answer.key);
      setKeyName("");
    });
  };
  const example = `curl -fsS -H "Authorization: Bearer $FORGE_REPORT_KEY" \\
  -H 'Content-Type: application/json' \\
  -d '{"state":"failure","context":"deploy","description":"tests failed"}' \\
  ${window.location.origin}${repoPath(name, "report")}`;

  return (
    <Panel header={<h2 className="font-semibold">Runner reports</h2>}>
      <div className="p-3 grid gap-2">
        {(error || failed) && <Alert>{error || failed}</Alert>}
        <p className="text-sm">
          Your runners report success or failure with a key that can do nothing else.
        </p>
        <pre className="text-xs bg-base-200 rounded-box p-2 overflow-x-auto">{example}</pre>
        {made && (
          <Alert kind="info">
            Copy this key now, it is not shown again: <code className="break-all">{made}</code>
          </Alert>
        )}
        {data?.map((k) => (
          <div key={k.id} className="flex items-center justify-between gap-2 text-sm">
            <span>
              <code>{k.name}</code>{" "}
              <span className="opacity-70">
                {k.last_used_at ? `last used ${new Date(k.last_used_at).toLocaleString()}` : "never used"}
              </span>
            </span>
            <Button onClick={() => run(() => sendJSON("DELETE", repoPath(name, `report-keys/${k.id}`), undefined, csrf))}>
              Revoke
            </Button>
          </div>
        ))}
        {data && (
          <form onSubmit={create} className="flex gap-2">
            <input
              className="input input-sm font-mono"
              placeholder="key name, such as runner"
              aria-label="Key name"
              value={keyName}
              onChange={(e) => setKeyName(e.target.value)}
              required
            />
            <Button variant="primary" type="submit">Create key</Button>
          </form>
        )}
      </div>
    </Panel>
  );
}

function Reminders({ name, csrf }) {
  const { data, error } = useData(repoPath(name, "reminders"));
  const [form, setForm] = useState(null);
  const [message, setMessage] = useState(null);
  const local = Intl.DateTimeFormat().resolvedOptions().timeZone;

  useEffect(() => {
    if (data) setForm({ ...data, days: data.days.join(", ") });
  }, [data]);

  const set = (field) => (e) =>
    setForm({ ...form, [field]: e.target.type === "checkbox" ? e.target.checked : e.target.value });
  const save = async (e) => {
    e.preventDefault();
    const days = form.days.split(",").map((d) => d.trim()).filter(Boolean).map(Number);
    try {
      await sendJSON("PUT", repoPath(name, "reminders"), { ...form, days, hour: Number(form.hour) }, csrf);
      setMessage({ kind: "info", text: "Saved." });
    } catch (err) {
      setMessage({ kind: "error", text: err.message });
    }
  };

  return (
    <Panel header={<h2 className="font-semibold">Card reminders</h2>}>
      <div className="p-3">
        {error && <Alert>{error}</Alert>}
        {message && <Alert kind={message.kind}>{message.text}</Alert>}
        {form && (
          <form onSubmit={save} className="grid gap-2 max-w-sm text-sm">
            <p>A card's scheduled date is its deadline. Cards that are done or closed are skipped.</p>
            <label className="grid gap-1">
              Days before (0 is the day itself)
              <input className="input input-sm" value={form.days} onChange={set("days")} />
            </label>
            <label className="grid gap-1">
              Hour to send (0 to 23)
              <input className="input input-sm" type="number" min="0" max="23" value={form.hour} onChange={set("hour")} required />
            </label>
            <label className="grid gap-1">
              Time zone
              <input className="input input-sm" value={form.timezone} onChange={set("timezone")} required />
            </label>
            {local && local !== form.timezone && (
              <div><Button onClick={() => setForm({ ...form, timezone: local })}>Use {local}</Button></div>
            )}
            <label className="flex items-center gap-2">
              <input type="checkbox" className="checkbox checkbox-sm" checked={form.overdue} onChange={set("overdue")} />
              Remind once when a card is overdue
            </label>
            <div><Button variant="primary" type="submit">Save reminders</Button></div>
          </form>
        )}
      </div>
    </Panel>
  );
}
