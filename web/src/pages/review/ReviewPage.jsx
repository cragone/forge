import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { getJSON, repoPath, sendJSON } from "../../api.js";
import Alert from "../../ui/Alert.jsx";
import Button from "../../ui/Button.jsx";
import Link from "../../ui/Link.jsx";
import Loading from "../../ui/Loading.jsx";
import Sheet from "../../ui/Sheet.jsx";
import { useData } from "../../ui/useData.js";
import { useMedia } from "../../ui/useMedia.js";
import Composer from "./Composer.jsx";
import FileDiff, { fileId } from "./FileDiff.jsx";
import FileTree, { treeOrder } from "./FileTree.jsx";
import Merge from "./Merge.jsx";
import Thread from "./Thread.jsx";
import ViewSettings from "./ViewSettings.jsx";
import { usePrefs } from "./prefs.js";
import { useActions, usePicker } from "./review.js";

const pollMs = 30000;
const noThreads = [];
const noLines = new Set();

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

// jumpTo scrolls to an element once it exists: the file holding it may still be
// loading. It gives up after a few seconds.
function jumpTo(id) {
  const until = Date.now() + 5000;
  const look = () => {
    const element = document.getElementById(id);
    if (element) element.scrollIntoView({ block: "center" });
    else if (Date.now() < until) requestAnimationFrame(look);
  };
  requestAnimationFrame(look);
}

// fromHash reads a link to a thread (#t=ID) or a line (#l=side:line:path).
function fromHash() {
  const hash = window.location.hash.slice(1);
  let m = hash.match(/^t=(\d+)$/);
  if (m) return { thread: Number(m[1]) };
  m = hash.match(/^l=(old|new):(\d+):(.+)$/);
  if (!m) return null;
  try {
    return { path: decodeURIComponent(m[3]), side: m[1], line: Number(m[2]) };
  } catch {
    return null;
  }
}

// ReviewPage shows one pull request: its details, its changed files and the
// conversation about them.
export default function ReviewPage({ name, number, session }) {
  const url = repoPath(name, `pulls/${encodeURIComponent(number)}`);
  const pull = useData(url);
  const list = useData(`${url}/files`);
  const revs = list.data;
  const threadList = useData(revs ? `${url}/threads?${new URLSearchParams({ base: revs.merge_base, head: revs.head_sha })}` : "");
  // A branch that is gone has no files, but its conversation stays.
  const unpinned = useData(list.error ? `${url}/threads` : "");
  const threadData = threadList.data || unpinned.data;
  const threads = threadData?.threads ?? noThreads;

  const [prefs, setPref] = usePrefs();
  const wide = useMedia("(min-width: 1024px)");
  const roomy = useMedia("(min-width: 640px)");
  const touch = useMedia("(pointer: coarse)");
  const [sheet, setSheet] = useState("");
  const [marks, setMarks] = useState({}); // viewed choices made on this page
  const [failed, setFailed] = useState("");
  const [target, setTarget] = useState(null);
  const [onlyOpen, setOnlyOpen] = useState(true);
  const visited = useRef(0);
  const hovered = useRef(null);

  const draftKey = `forge.draft.${name}.${number}`;
  const actions = useActions(url, session, draftKey, () => {
    (list.error ? unpinned : threadList).reload?.();
  });
  const { pick, setPick, forFile } = usePicker(`forge.pick.${name}.${number}`, revs?.head_sha, touch, !!session);

  useEffect(() => setMarks({}), [list.data]);

  const ordered = useMemo(() => (revs ? [...revs.files].sort(treeOrder) : []), [revs]);
  const files = ordered.map((f) => (f.path in marks ? { ...f, viewed: marks[f.path] } : f));
  const [current, pickFile] = useCurrentFile(revs);
  const moved = useMoved(url, revs?.head_sha);
  const split = prefs.split && wide;

  // Which file shows each thread. Old-side threads are on the file's old path.
  const byFile = new Map();
  const general = [];
  for (const t of threads) {
    if (!t.path) {
      general.push(t);
      continue;
    }
    const path = (t.current || t).path;
    const file = ordered.find((f) => (t.side === "old" ? f.old_path || f.path : f.path) === path);
    if (file) byFile.set(file.path, [...(byFile.get(file.path) || []), t]);
  }
  const fileOf = (thread) => [...byFile].find(([, list]) => list.includes(thread))?.[0];

  // Unresolved threads in the order the page shows them.
  const lineOf = (t) => t.current?.line ?? 0;
  const unresolved = [
    ...general,
    ...ordered.flatMap((f) => [...(byFile.get(f.path) || [])].sort((a, b) => lineOf(a) - lineOf(b))),
    ...threads.filter((t) => t.path && !fileOf(t)),
  ].filter((t) => !t.resolved);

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

  const goToFile = (path) => {
    setSheet("");
    pickFile(path);
    // After the sheet closes, which would otherwise restore the old position.
    requestAnimationFrame(() => document.getElementById(fileId(path))?.scrollIntoView());
  };

  const goToThread = (thread) => {
    setSheet("");
    visited.current = thread.id;
    const path = fileOf(thread);
    setTarget({ thread: thread.id, path });
    jumpTo(`thread-${thread.id}`);
  };

  // A link to a thread or a line is followed once the page knows where it is.
  const followed = useRef("");
  const ready = !!revs && !!threadData;
  const follow = useRef(null);
  follow.current = () => {
    const link = fromHash();
    if (!link || !ready) return;
    followed.current = window.location.hash;
    if (link.thread) {
      const thread = threads.find((t) => t.id === link.thread);
      if (thread) goToThread(thread);
      return;
    }
    const file = ordered.find((f) => (link.side === "old" ? f.old_path || f.path : f.path) === link.path);
    if (!file) return;
    setTarget({ path: file.path, wanted: `${link.side}:${link.line}` });
    setPick({ path: link.path, side: link.side, anchor: link.line, start: link.line, end: link.line, writing: false });
    jumpTo(fileId(file.path));
    setTimeout(() => document.querySelector("td.d-picked")?.scrollIntoView({ block: "center" }), 800);
  };
  useEffect(() => {
    const onHash = () => follow.current();
    if (followed.current !== window.location.hash) onHash();
    window.addEventListener("hashchange", onHash);
    return () => window.removeEventListener("hashchange", onHash);
  }, [ready]);

  const move = (by) => {
    const at = files.findIndex((f) => f.path === current);
    const next = files[Math.max(0, Math.min(files.length - 1, at + by))];
    if (next) goToFile(next.path);
  };

  const moveThread = (by) => {
    if (!unresolved.length) return;
    const at = unresolved.findIndex((t) => t.id === visited.current);
    const next = at < 0 ? (by > 0 ? 0 : unresolved.length - 1) : (at + by + unresolved.length) % unresolved.length;
    goToThread(unresolved[next]);
  };

  const keys = useRef({});
  keys.current = {
    j: () => move(1),
    k: () => move(-1),
    n: () => moveThread(1),
    p: () => moveThread(-1),
    v: () => {
      const file = files.find((f) => f.path === current);
      if (file && session) setViewed(file, !file.viewed);
    },
    // On the line under the pointer, or else on the pull request.
    c: () => {
      if (!session) return;
      const line = hovered.current;
      if (line) setPick({ ...line, anchor: line.start, end: line.start, writing: true });
      else document.querySelector("#conversation textarea")?.focus();
    },
    r: () => {
      const thread = threads.find((t) => t.id === visited.current);
      if (thread && session) actions.setResolved(thread, !thread.resolved).catch((e) => setFailed(e.message));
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

  // Remember the line and thread under the pointer, for "c" and "r".
  const onPointer = (e) => {
    const thread = e.target.closest("[data-thread]");
    if (thread) visited.current = Number(thread.dataset.thread);
    const path = e.target.closest("section[data-path]")?.dataset.path;
    const [side, line] = e.target.closest("[data-at]")?.dataset.at.split(":") ?? [];
    const file = side && ordered.find((f) => f.path === path);
    hovered.current = file ? { path: side === "old" ? file.old_path || file.path : file.path, side, start: Number(line) } : null;
  };

  // The form for a new line comment: under the line with a mouse, in a sheet
  // with a finger.
  const lines = pick && (pick.start === pick.end ? `line ${pick.start}` : `lines ${pick.start}–${pick.end}`);
  const pickFileNow = pick && ordered.find((f) => (pick.side === "old" ? f.old_path || f.path : f.path) === pick.path);
  const form = pick?.writing && (
    <div className="my-1 rounded-box border border-primary bg-base-100 p-2 font-sans whitespace-normal">
      <p className="text-xs opacity-70 mb-1 break-all">
        {pick.path}, {lines}{pick.side === "old" ? " (before)" : ""}{" "}
        <a className="link" href={`#l=${pick.side}:${pick.start}:${encodeURIComponent(pick.path)}`}>link</a>
      </p>
      <Composer
        key={`${pick.side}:${pick.start}:${pick.end}:${pick.path}`}
        draftKey={`${draftKey}.line.${pick.side}.${pick.start}.${pick.end}.${pick.path}`}
        label="Comment on these lines"
        autoFocus
        onCancel={() => setPick(null)}
        onSubmit={async (body) => {
          const thread = await actions.start(body, {
            path: pick.path,
            side: pick.side,
            start_line: pick.start,
            line: pick.end,
            commit: pick.side === "old" ? revs.merge_base : revs.head_sha,
          });
          visited.current = thread.id;
          setPick(null);
        }}
      />
    </div>
  );
  const composerFor = (file) => (side, n) =>
    !touch && pickFileNow?.path === file.path && pick.side === side && pick.end === n ? form : null;

  const back = `/r/${encodeURIComponent(name)}/pulls`;
  const p = pull.data;
  const viewed = files.filter((f) => f.viewed).length;
  const additions = files.reduce((n, f) => n + f.additions, 0);
  const deletions = files.reduce((n, f) => n + f.deletions, 0);
  const listed = onlyOpen ? unresolved : threads;

  const badge = (file) => {
    const count = (byFile.get(file.path) || []).filter((t) => !t.resolved).length;
    return count > 0 ? <span className="badge badge-warning badge-xs" title="Unresolved threads">{count}</span> : null;
  };
  const stepper = (
    <>
      <button type="button" className="btn btn-ghost btn-sm btn-square min-h-11 lg:min-h-8" aria-label="Previous unresolved thread" disabled={!unresolved.length} onClick={() => moveThread(-1)}>‹</button>
      <button type="button" className="btn btn-ghost btn-sm btn-square min-h-11 lg:min-h-8" aria-label="Next unresolved thread" disabled={!unresolved.length} onClick={() => moveThread(1)}>›</button>
    </>
  );

  return (
    <section aria-labelledby="pull-heading" className="pb-20 lg:pb-0" onMouseOver={onPointer}>
      <p className="mb-2 text-sm">
        <Link to={back}>Pull requests</Link> / #{number}
      </p>
      {(pull.error || list.error) && <Alert>{pull.error || list.error}</Alert>}
      {(threadList.error || unpinned.error) && <Alert>{threadList.error || unpinned.error}</Alert>}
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
          {session && p.can_merge && revs && (
            <Merge
              url={url}
              pull={p}
              head={revs.head_sha}
              csrf={session.csrf_token}
              unresolved={unresolved.length}
              onMerged={() => {
                pull.reload();
                list.reload();
              }}
            />
          )}
        </>
      )}

      {threadData && (
        <section id="conversation" aria-label="Comments on the pull request" className="my-4 max-w-3xl">
          {general.map((t) => (
            <Thread key={t.id} thread={t} actions={actions} focused={target?.thread === t.id} />
          ))}
          {session ? (
            <div className="mt-2">
              <Composer draftKey={`${draftKey}.general`} label="Comment on this pull request" onSubmit={(body) => actions.start(body)} />
            </div>
          ) : (
            <p className="text-sm"><Link to="/login">Sign in</Link> to comment.</p>
          )}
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
            {` · ${unresolved.length} unresolved`}
            {revs.truncated && " · the list is cut short"}
          </p>
          {failed && <Alert>{failed}</Alert>}
          <div className="lg:grid lg:grid-cols-[17rem_minmax(0,1fr)] lg:gap-4 lg:items-start">
            {wide && (
              <aside className="sticky top-2 max-h-[calc(100dvh-1rem)] overflow-y-auto pr-1">
                <div className="flex items-center gap-1 mb-2">
                  <button type="button" className="btn btn-sm flex-1" onClick={() => setSheet("threads")}>
                    Conversation <span className="badge badge-warning badge-sm">{unresolved.length}</span>
                  </button>
                  {stepper}
                </div>
                <ViewSettings prefs={prefs} setPref={setPref} canSplit />
                <div className="divider my-1" />
                <FileTree files={files} current={current} onPick={goToFile} badge={badge} />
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
                  wrap={split || prefs.wrap}
                  compact={!roomy}
                  ignoreSpace={prefs.ignoreSpace}
                  onViewed={session ? setViewed : undefined}
                  threads={byFile.get(f.path) || noThreads}
                  wanted={target?.path === f.path && target.wanted ? new Set([target.wanted]) : noLines}
                  target={target}
                  actions={actions}
                  pick={forFile(f)}
                  composer={composerFor(f)}
                />
              ))}
              {files.length === 0 && <p className="opacity-70">No changes.</p>}
            </div>
          </div>
        </>
      )}

      {!wide && revs && (
        <nav aria-label="Review" className="fixed inset-x-0 bottom-0 z-20 border-t border-base-300 bg-base-200 p-2 pb-[max(0.5rem,env(safe-area-inset-bottom))]">
          {touch && pick && !pick.writing ? (
            <div className="flex items-center gap-2">
              <span className="flex-1 min-w-0 text-sm">
                {lines} selected
                {pick.start === pick.end && <span className="block text-xs opacity-70">Tap another for a range</span>}
              </span>
              <button type="button" className="btn btn-ghost min-h-11" onClick={() => setPick(null)}>Cancel</button>
              <button type="button" className="btn btn-primary min-h-11" onClick={() => setPick({ ...pick, writing: true })}>Comment</button>
            </div>
          ) : (
            <div className="flex items-center gap-1">
              <button type="button" className="btn btn-ghost flex-1 min-h-11" onClick={() => setSheet("files")}>
                Files {session ? `${viewed}/${files.length}` : files.length}
              </button>
              {stepper}
              <button type="button" className="btn btn-ghost min-h-11" onClick={() => setSheet("threads")}>
                Comments <span className="badge badge-warning badge-sm">{unresolved.length}</span>
              </button>
            </div>
          )}
        </nav>
      )}

      {moved && (
        <div role="status" className="fixed inset-x-2 bottom-20 z-30 mx-auto flex max-w-md items-center justify-between gap-2 rounded-box bg-info text-info-content p-3 shadow-lg lg:bottom-4">
          <span className="text-sm">This branch has new commits.</span>
          <Button
            onClick={() => {
              setPick(null);
              list.reload();
              pull.reload();
            }}
          >
            Reload
          </Button>
        </div>
      )}

      {touch && form && (
        <Sheet title="New comment" onClose={() => setPick(null)}>{form}</Sheet>
      )}
      {sheet === "files" && (
        <Sheet title="Changed files" onClose={() => setSheet("")}>
          <ViewSettings prefs={prefs} setPref={setPref} canSplit={false} />
          <div className="divider my-1" />
          <FileTree files={files} current={current} onPick={goToFile} badge={badge} />
        </Sheet>
      )}
      {sheet === "threads" && (
        <Sheet title="Conversation" onClose={() => setSheet("")}>
          <label className="flex items-center gap-2 text-sm min-h-11">
            <input type="checkbox" className="checkbox checkbox-sm" checked={onlyOpen} onChange={(e) => setOnlyOpen(e.target.checked)} />
            Unresolved only
          </label>
          {listed.map((t) => (
            <Thread key={t.id} thread={t} actions={actions} place anchor={false} onJump={goToThread} />
          ))}
          {listed.length === 0 && <p className="text-sm opacity-70">{onlyOpen ? "Nothing unresolved." : "No comments yet."}</p>}
        </Sheet>
      )}
      {sheet === "keys" && (
        <Sheet title="Keyboard shortcuts" onClose={() => setSheet("")}>
          <dl className="grid grid-cols-[4rem_1fr] gap-1 text-sm">
            {[
              ["j", "Next file"],
              ["k", "Previous file"],
              ["n", "Next unresolved thread"],
              ["p", "Previous unresolved thread"],
              ["c", "Comment on the line under the pointer"],
              ["r", "Resolve or reopen the thread"],
              ["v", "Mark the file viewed"],
              ["?", "This list"],
            ].map(([key, what]) => (
              <div key={key} className="contents">
                <dt><kbd className="kbd kbd-sm">{key}</kbd></dt>
                <dd>{what}</dd>
              </div>
            ))}
          </dl>
        </Sheet>
      )}
    </section>
  );
}
