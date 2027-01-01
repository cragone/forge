import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { getJSON, repoPath, sendJSON } from "../../api.js";
import Alert from "../../ui/Alert.jsx";
import Button from "../../ui/Button.jsx";
import Link from "../../ui/Link.jsx";
import Loading from "../../ui/Loading.jsx";
import Sheet from "../../ui/Sheet.jsx";
import { useData } from "../../ui/useData.js";
import { useMedia } from "../../ui/useMedia.js";
import FileDiff, { fileId } from "./FileDiff.jsx";
import FileTree, { treeOrder } from "./FileTree.jsx";
import ViewSettings from "./ViewSettings.jsx";
import { usePrefs } from "./prefs.js";

const pollMs = 30000;

// useCurrentFile is the path of the file at the top of the window, or the one
// just jumped to: near the end of a page a file cannot reach the top. pick
// chooses a file until the reader scrolls by hand.
function useCurrentFile(files) {
  const [current, setCurrent] = useState("");
  const picked = useRef("");
  const pick = useCallback((path) => {
    picked.current = path;
    setCurrent(path);
  }, []);
  useEffect(() => {
    let frame = 0;
    const find = () => {
      frame = 0;
      const section = [...document.querySelectorAll("section[data-path]")].find((s) => s.getBoundingClientRect().bottom > 80);
      setCurrent(picked.current || (section?.dataset.path ?? ""));
    };
    const release = () => {
      picked.current = "";
    };
    const byHand = ["wheel", "touchstart", "mousedown"];
    byHand.forEach((type) => window.addEventListener(type, release, { passive: true }));
    const onScroll = () => {
      frame ||= requestAnimationFrame(find);
    };
    find();
    window.addEventListener("scroll", onScroll, { passive: true });
    return () => {
      window.removeEventListener("scroll", onScroll);
      byHand.forEach((type) => window.removeEventListener(type, release));
      cancelAnimationFrame(frame);
    };
  }, [files]);
  return [current, pick];
}

// useMoved turns true when the pull request's head is no longer the one shown.
// The page says so and waits: it does not change under the reader.
function useMoved(url, head) {
  const [moved, setMoved] = useState(false);
  useEffect(() => {
    setMoved(false);
    if (!head) return undefined;
    const timer = setInterval(() => {
      if (document.hidden) return;
      getJSON(url)
        .then((p) => p.head_sha && setMoved(p.head_sha !== head))
        .catch(() => {});
    }, pollMs);
    return () => clearInterval(timer);
  }, [url, head]);
  return moved;
}

// ReviewPage shows one pull request: its details and its changed files.
export default function ReviewPage({ name, number, session }) {
  const url = repoPath(name, `pulls/${encodeURIComponent(number)}`);
  const pull = useData(url);
  const list = useData(`${url}/files`);
  const comments = useData(`${url}/comments`);
  const [prefs, setPref] = usePrefs();
  const wide = useMedia("(min-width: 1024px)");
  const roomy = useMedia("(min-width: 640px)");
  const [sheet, setSheet] = useState("");
  const [marks, setMarks] = useState({}); // viewed choices made on this page
  const [failed, setFailed] = useState("");

  useEffect(() => setMarks({}), [list.data]);

  const revs = list.data;
  const ordered = useMemo(() => (revs ? [...revs.files].sort(treeOrder) : []), [revs]);
  const files = ordered.map((f) => (f.path in marks ? { ...f, viewed: marks[f.path] } : f));
  const [current, pick] = useCurrentFile(revs);
  const moved = useMoved(url, revs?.head_sha);
  const split = prefs.split && wide;

  const setViewed = async (file, viewed) => {
    setFailed("");
    setMarks((m) => ({ ...m, [file.path]: viewed }));
    try {
      if (viewed) await sendJSON("PUT", `${url}/viewed`, { path: file.path, blob: file.blob || file.old_blob }, session.csrf_token);
      else await sendJSON("DELETE", `${url}/viewed?${new URLSearchParams({ path: file.path })}`, undefined, session.csrf_token);
    } catch (e) {
      setMarks((m) => ({ ...m, [file.path]: !viewed }));
      setFailed(e.message);
    }
  };

  const goTo = (path) => {
    setSheet("");
    pick(path);
    // After the sheet closes, which would otherwise restore the old position.
    requestAnimationFrame(() => document.getElementById(fileId(path))?.scrollIntoView());
  };

  const move = (by) => {
    const at = files.findIndex((f) => f.path === current);
    const next = files[Math.max(0, Math.min(files.length - 1, at + by))];
    if (next) goTo(next.path);
  };

  const keys = useRef({});
  keys.current = {
    j: () => move(1),
    k: () => move(-1),
    v: () => {
      const file = files.find((f) => f.path === current);
      if (file && session) setViewed(file, !file.viewed);
    },
    "?": () => setSheet("keys"),
  };
  useEffect(() => {
    const onKey = (e) => {
      if (e.ctrlKey || e.metaKey || e.altKey || e.target.closest("input, textarea, select, dialog")) return;
      const action = keys.current[e.key];
      if (action) {
        e.preventDefault();
        action();
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, []);

  const back = `/r/${encodeURIComponent(name)}/pulls`;
  const p = pull.data;
  const viewed = files.filter((f) => f.viewed).length;
  const additions = files.reduce((n, f) => n + f.additions, 0);
  const deletions = files.reduce((n, f) => n + f.deletions, 0);

  return (
    <section aria-labelledby="pull-heading" className="pb-20 lg:pb-0">
      <p className="mb-2 text-sm">
        <Link to={back}>Pull requests</Link> / #{number}
      </p>
      {(pull.error || list.error) && <Alert>{pull.error || list.error}</Alert>}
      {!pull.error && !p && <Loading />}
      {p && (
        <>
          <h2 id="pull-heading" className="text-xl font-semibold my-2 break-words">
            {p.title} <span className="badge badge-ghost align-middle">{p.state}</span>
          </h2>
          <p className="font-mono text-sm mb-2 break-words">
            {p.head} → {p.base} · opened by {p.author}
            {p.merged_by && ` · merged by ${p.merged_by}`}
          </p>
          {p.body && <p className="whitespace-pre-wrap my-4 max-w-3xl">{p.body}</p>}
        </>
      )}

      {comments.data?.length > 0 && (
        <section aria-labelledby="comments-heading" className="my-4 max-w-3xl">
          <h3 id="comments-heading" className="font-semibold mb-2">Comments</h3>
          <ul className="flex flex-col gap-2">
            {comments.data.map((c) => (
              <li key={c.id} className="bg-base-200 rounded-box p-3">
                <p className="text-sm font-mono mb-1">{c.author}</p>
                <p className="whitespace-pre-wrap break-words">{c.body}</p>
              </li>
            ))}
          </ul>
        </section>
      )}

      {!list.error && !revs && <Loading />}
      {revs && (
        <>
          <p className="text-sm my-3">
            {files.length} file{files.length === 1 ? "" : "s"} changed{" "}
            <span className="font-mono">
              <span className="text-success">+{additions}</span> <span className="text-error">−{deletions}</span>
            </span>
            {session && ` · ${viewed} of ${files.length} viewed`}
            {revs.truncated && " · the list is cut short"}
          </p>
          {failed && <Alert>{failed}</Alert>}
          <div className="lg:grid lg:grid-cols-[17rem_minmax(0,1fr)] lg:gap-4 lg:items-start">
            {wide && (
              <aside className="sticky top-2 max-h-[calc(100dvh-1rem)] overflow-y-auto pr-1">
                <ViewSettings prefs={prefs} setPref={setPref} canSplit />
                <div className="divider my-1" />
                <FileTree files={files} current={current} onPick={goTo} />
                <button type="button" className="btn btn-ghost btn-xs mt-2" onClick={() => setSheet("keys")}>Keyboard shortcuts (?)</button>
              </aside>
            )}
            <div className="min-w-0">
              {files.map((f) => (
                <FileDiff
                  key={f.path}
                  name={name}
                  number={number}
                  file={f}
                  revs={revs}
                  split={split}
                  wrap={prefs.wrap}
                  compact={!roomy}
                  ignoreSpace={prefs.ignoreSpace}
                  onViewed={session ? setViewed : undefined}
                />
              ))}
              {files.length === 0 && <p className="opacity-70">No changes.</p>}
            </div>
          </div>
        </>
      )}

      {!wide && revs && (
        <nav aria-label="Review" className="fixed inset-x-0 bottom-0 z-20 flex gap-1 border-t border-base-300 bg-base-200 p-2 pb-[max(0.5rem,env(safe-area-inset-bottom))]">
          <button type="button" className="btn btn-ghost flex-1 min-h-11" onClick={() => setSheet("files")}>
            Files {session ? `${viewed}/${files.length}` : files.length}
          </button>
          <button type="button" className="btn btn-ghost btn-square min-h-11" aria-label="Previous file" onClick={() => move(-1)}>↑</button>
          <button type="button" className="btn btn-ghost btn-square min-h-11" aria-label="Next file" onClick={() => move(1)}>↓</button>
          <button type="button" className="btn btn-ghost min-h-11" onClick={() => setSheet("view")}>View</button>
        </nav>
      )}

      {moved && (
        <div role="status" className="fixed inset-x-2 bottom-20 z-30 mx-auto flex max-w-md items-center justify-between gap-2 rounded-box bg-info text-info-content p-3 shadow-lg lg:bottom-4">
          <span className="text-sm">This branch has new commits.</span>
          <Button
            onClick={() => {
              list.reload();
              pull.reload();
              comments.reload();
            }}
          >
            Reload
          </Button>
        </div>
      )}

      {sheet === "files" && (
        <Sheet title="Changed files" onClose={() => setSheet("")}>
          <FileTree files={files} current={current} onPick={goTo} />
        </Sheet>
      )}
      {sheet === "view" && (
        <Sheet title="View" onClose={() => setSheet("")}>
          <ViewSettings prefs={prefs} setPref={setPref} canSplit={false} />
        </Sheet>
      )}
      {sheet === "keys" && (
        <Sheet title="Keyboard shortcuts" onClose={() => setSheet("")}>
          <dl className="grid grid-cols-[4rem_1fr] gap-1 text-sm">
            <dt><kbd className="kbd kbd-sm">j</kbd></dt><dd>Next file</dd>
            <dt><kbd className="kbd kbd-sm">k</kbd></dt><dd>Previous file</dd>
            <dt><kbd className="kbd kbd-sm">v</kbd></dt><dd>Mark the file viewed</dd>
            <dt><kbd className="kbd kbd-sm">?</kbd></dt><dd>This list</dd>
          </dl>
        </Sheet>
      )}
    </section>
  );
}
