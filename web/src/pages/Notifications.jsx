import { useEffect, useState } from "react";
import { sendJSON } from "../api.js";
import Alert from "../ui/Alert.jsx";
import Button from "../ui/Button.jsx";
import Link from "../ui/Link.jsx";
import Loading from "../ui/Loading.jsx";
import Panel from "../ui/Panel.jsx";
import { useData } from "../ui/useData.js";
import { currentSubscription, enablePush, pushSupported } from "../push.js";

// Notifications is the signed-in user's page: this device, their rules and the
// latest notifications. Rules are added on each repository's Notifications tab.
export default function Notifications({ session }) {
  if (!session) {
    return <p><Link to="/login">Sign in</Link> to see your notifications.</p>;
  }
  return (
    <section className="grid gap-4">
      <h1 className="text-2xl font-semibold">Notifications</h1>
      <Devices csrf={session.csrf_token} />
      <Rules csrf={session.csrf_token} />
      <Inbox csrf={session.csrf_token} />
    </section>
  );
}

function Devices({ csrf }) {
  const { data, error, reload } = useData("/api/push/subscriptions");
  const [endpoint, setEndpoint] = useState("");
  const [message, setMessage] = useState(null);

  useEffect(() => {
    if (pushSupported()) currentSubscription().then((s) => setEndpoint(s?.endpoint || ""));
  }, [data]);

  const run = async (action) => {
    setMessage(null);
    try {
      await action();
    } catch (e) {
      setMessage({ kind: "error", text: e.message });
    }
    reload();
  };
  const here = data?.some((d) => d.endpoint === endpoint);

  return (
    <Panel header={<h2 className="font-semibold">Devices</h2>}>
      <div className="p-3 grid gap-2">
        {message && <Alert kind={message.kind}>{message.text}</Alert>}
        {error && <Alert>{error}</Alert>}
        {!pushSupported() && (
          <p className="text-sm">
            This browser cannot receive pushes. On an iPhone or iPad, add forge to the home screen and open it from there.
          </p>
        )}
        {data?.length === 0 && <p className="text-sm opacity-70">No device receives notifications yet.</p>}
        {data?.map((d) => (
          <div key={d.id} className="flex items-center justify-between gap-2 text-sm">
            <span>
              {d.label} {d.endpoint === endpoint && <span className="badge badge-sm">this device</span>}
            </span>
            <Button onClick={() => run(() => sendJSON("DELETE", `/api/push/subscriptions/${d.id}`, undefined, csrf))}>
              Remove
            </Button>
          </div>
        ))}
        <div className="flex gap-2">
          {pushSupported() && !here && (
            <Button variant="primary" onClick={() => run(() => enablePush(csrf))}>Enable on this device</Button>
          )}
          {data?.length > 0 && (
            <Button
              onClick={() =>
                run(async () => {
                  const { sent } = await sendJSON("POST", "/api/push/test", {}, csrf);
                  setMessage({ kind: "info", text: `Test sent to ${sent} device(s).` });
                })
              }
            >
              Send a test
            </Button>
          )}
        </div>
      </div>
    </Panel>
  );
}

function Rules({ csrf }) {
  const { data, error, reload } = useData("/api/notify/rules");
  const [failed, setFailed] = useState("");
  const remove = (id) =>
    sendJSON("DELETE", `/api/notify/rules/${id}`, undefined, csrf)
      .then(reload)
      .catch((e) => setFailed(e.message));

  return (
    <Panel header={<h2 className="font-semibold">Your rules</h2>}>
      <div className="p-3 grid gap-2">
        {(error || failed) && <Alert>{error || failed}</Alert>}
        {data?.length === 0 && (
          <p className="text-sm opacity-70">No rules. Add one on a repository's Notifications tab.</p>
        )}
        {data?.map((r) => (
          <div key={r.id} className="flex items-center justify-between gap-2 text-sm">
            <span>
              <Link to={`/r/${encodeURIComponent(r.repo)}/notifications`}>{r.repo}</Link>: {r.events.join(", ")}
              {r.context && <> (runner {r.context})</>}
            </span>
            <Button onClick={() => remove(r.id)}>Remove</Button>
          </div>
        ))}
      </div>
    </Panel>
  );
}

function Inbox({ csrf }) {
  const { data, error, reload } = useData("/api/notifications");
  const markRead = () => sendJSON("POST", "/api/notifications/read", {}, csrf).then(reload).catch(reload);

  return (
    <Panel
      header={
        <>
          <h2 className="font-semibold">Recent</h2>
          {data?.unread > 0 && <Button onClick={markRead}>Mark {data.unread} as read</Button>}
        </>
      }
    >
      <div className="divide-y divide-base-300">
        {error && <div className="px-3"><Alert>{error}</Alert></div>}
        {!error && !data && <div className="p-3"><Loading /></div>}
        {data?.notifications.length === 0 && <p className="p-3 text-sm opacity-70">Nothing yet.</p>}
        {data?.notifications.map((n) => (
          <div key={n.id} className={`p-3 ${n.read_at ? "opacity-60" : ""}`}>
            <div className="font-semibold">
              {n.url.startsWith("/") ? (
                <Link to={n.url}>{n.title}</Link>
              ) : (
                <a className="link" href={n.url} target="_blank" rel="noreferrer">{n.title}</a>
              )}
            </div>
            <div className="text-sm">{n.body}</div>
            <div className="text-xs opacity-70">{new Date(n.created_at).toLocaleString()}</div>
          </div>
        ))}
      </div>
    </Panel>
  );
}
