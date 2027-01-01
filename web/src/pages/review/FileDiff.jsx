import { useEffect, useMemo, useRef, useState } from "react";
import { getJSON, repoPath } from "../../api.js";
import { langFor } from "../../diff/highlight.js";
import { decorate, fullRows, hunkRows, lineKeys } from "../../diff/rows.js";
import Alert from "../../ui/Alert.jsx";
import Button from "../../ui/Button.jsx";
import Loading from "../../ui/Loading.jsx";
import DiffTable from "./DiffTable.jsx";
import Thread from "./Thread.jsx";

// Files with more changed lines than this, and lockfiles, start closed.
const largeChange = 1500;
const lockfile = /(^|\/)(package-lock\.json|yarn\.lock|pnpm-lock\.yaml|go\.sum|flake\.lock|Cargo\.lock)$/;
const image = /\.(png|jpe?g|gif|webp|bmp|ico)$/i;

export const fileId = (path) => `file-${encodeURIComponent(path)}`;

// useNear turns true once the element comes close to the window.
function useNear(ref) {
  const [near, setNear] = useState(false);
  useEffect(() => {
    if (near) return undefined;
    const observer = new IntersectionObserver(
      (entries) => entries.some((e) => e.isIntersecting) && setNear(true),
      { rootMargin: "800px 0px" },
    );
    observer.observe(ref.current);
    return () => observer.disconnect();
  }, [near, ref]);
  return near;
}

function Images({ name, file, revs }) {
  const side = (label, commit, path) => (
    <figure className="flex-1 min-w-0">
      <figcaption className="text-xs opacity-70 mb-1">{label}</figcaption>
      <img className="max-w-full border border-base-300 rounded" src={repoPath(name, "raw", { ref: commit, path })} alt={`${label}: ${path}`} />
    </figure>
  );
  return (
    <div className="flex flex-col sm:flex-row gap-4 p-3">
      {file.old_blob && side("Before", revs.merge_base, file.old_path || file.path)}
      {file.blob && side("After", revs.head_sha, file.path)}
    </div>
  );
}

// FileDiff is one changed file. It fetches its diff only when it is open and
// near the window, pinned to the commits the file list was made from.
//
// threads are the ones on this file. wanted holds lineKeys that must be on
// screen for something other than a thread. target is where a jump is headed.
export default function FileDiff({ name, number, file, revs, split, wrap, compact, ignoreSpace, onViewed, threads, wanted, target, actions, pick, composer }) {
  const ref = useRef(null);
  const near = useNear(ref);
  const large = file.additions + file.deletions > largeChange || lockfile.test(file.path);
  const [open, setOpen] = useState(!file.viewed && !large);
  const targeted = target?.path === file.path;
  useEffect(() => {
    if (targeted) setOpen(true);
  }, [target]);
  const [diff, setDiff] = useState(null);
  const [full, setFull] = useState(null);
  const [revealed, setRevealed] = useState([]);
  const [error, setError] = useState("");

  // A new version of the file, or a whitespace change, starts over.
  const version = [revs.merge_base, revs.head_sha, ignoreSpace].join();
  useEffect(() => {
    setDiff(null);
    setFull(null);
    setRevealed([]);
    setError("");
  }, [version]);

  const url = (context) =>
    repoPath(name, `pulls/${encodeURIComponent(number)}/files/diff`, {
      path: file.path,
      base: revs.merge_base,
      head: revs.head_sha,
      ...(ignoreSpace ? { w: "1" } : {}),
      ...(context ? { context } : {}),
    });

  useEffect(() => {
    if (!open || !(near || targeted) || diff) return undefined;
    let live = true;
    getJSON(url())
      .then((d) => live && setDiff(d))
      .catch((e) => live && setError(e.message));
    return () => {
      live = false;
    };
  }, [open, near, targeted, diff, version]);

  const loadFull = async () => {
    if (full) return true;
    try {
      const d = await getJSON(url("100000"));
      if (d.too_large) {
        setError("This file is too large to show more of.");
        return false;
      }
      setFull(d);
      return true;
    } catch (e) {
      setError(e.message);
      return false;
    }
  };

  const reveal = async (from, to) => {
    setError("");
    if (await loadFull()) setRevealed((list) => [...list, [from, to]]);
  };

  // Threads sit under the last of their lines.
  const at = new Map();
  const loose = [];
  for (const t of threads) {
    if (!t.current) {
      loose.push(t);
      continue;
    }
    const key = `${t.side}:${t.current.line}`;
    at.set(key, [...(at.get(key) || []), t]);
  }
  const needed = new Set([...at.keys(), ...wanted]);
  const neededKey = [...needed].sort().join();

  const lang = langFor(file.path);
  const fullLines = useMemo(() => full && decorate(full.hunks.flatMap((h) => h.lines), lang), [full, lang]);
  const hunks = useMemo(() => diff && diff.hunks.map((h) => ({ ...h, lines: decorate(h.lines, lang) })), [diff, lang]);
  const rows = useMemo(() => {
    if (fullLines) return fullRows(fullLines, revealed, needed);
    return hunks ? hunkRows(hunks) : null;
  }, [hunks, fullLines, revealed, neededKey]);

  const onScreen = new Set(rows?.flatMap((r) => (r.line ? lineKeys(r.line) : [])));
  const hidden = rows && [...needed].some((k) => !onScreen.has(k));
  // A comment on a line the short diff leaves out needs the whole file.
  useEffect(() => {
    if (hidden && !full && !file.binary) loadFull();
  }, [hidden, full]);
  // Whatever still has no line to sit under is listed above the diff.
  if (rows) {
    for (const [key, list] of at) {
      if (!onScreen.has(key) && (full || file.binary || diff?.too_large)) loose.push(...list);
    }
  } else if (file.binary || diff?.too_large) {
    loose.push(...[...at.values()].flat());
  }
  const show = (t) => <Thread key={t.id} thread={t} actions={actions} focused={target?.thread === t.id} />;
  const below = (side, n) => {
    const list = at.get(`${side}:${n}`);
    const form = composer?.(side, n);
    return list || form ? (
      <>
        {list?.map(show)}
        {form}
      </>
    ) : null;
  };
  const openCount = threads.filter((t) => !t.resolved).length;

  const changed = file.additions + file.deletions;
  const title = file.old_path ? `${file.old_path} → ${file.path}` : file.path;

  let body = null;
  if (file.binary) {
    body = image.test(file.path) ? <Images name={name} file={file} revs={revs} /> : <p className="p-3 text-sm opacity-70">Binary file.</p>;
  } else if (diff?.too_large) {
    body = <p className="p-3 text-sm opacity-70">This diff is too large to show.</p>;
  } else if (rows && rows.length === 0) {
    body = <p className="p-3 text-sm opacity-70">{file.status === "renamed" ? "Renamed without changes." : "No changes to show."}</p>;
  } else if (rows) {
    body = <DiffTable rows={rows} split={split} wrap={wrap} compact={compact} onReveal={reveal} pick={pick} below={below} />;
  } else if (!error) {
    // Hold about the room the diff will take, so the page moves less.
    body = (
      <div style={{ minHeight: `${Math.min(changed + 6, 60) * 1.25}rem` }}>
        <Loading />
      </div>
    );
  }

  return (
    <section ref={ref} id={fileId(file.path)} data-path={file.path} aria-label={file.path} className="border border-base-300 rounded-box mb-4 scroll-mt-2">
      <header className={`sticky top-0 z-10 flex items-center gap-2 bg-base-200 px-2 rounded-t-box ${open ? "border-b border-base-300" : "rounded-b-box"}`}>
        <button type="button" className="btn btn-ghost btn-square btn-sm min-h-11 lg:min-h-8" aria-expanded={open} aria-label={open ? "Collapse file" : "Expand file"} onClick={() => setOpen(!open)}>
          {open ? "▾" : "▸"}
        </button>
        <h3 className="flex-1 min-w-0 font-mono text-xs sm:text-sm break-all py-1" title={title}>{title}</h3>
        {openCount > 0 && <span className="badge badge-warning badge-sm whitespace-nowrap">{openCount} open</span>}
        <span className="font-mono text-xs whitespace-nowrap">
          <span className="text-success">+{file.additions}</span> <span className="text-error">−{file.deletions}</span>
        </span>
        {onViewed && (
          <label className="flex items-center gap-1 text-xs min-h-11 lg:min-h-8 pl-2 cursor-pointer">
            <input
              type="checkbox"
              className="checkbox checkbox-sm"
              checked={file.viewed}
              onChange={(e) => {
                setOpen(!e.target.checked);
                onViewed(file, e.target.checked);
              }}
            />
            Viewed
          </label>
        )}
      </header>
      {open && (
        <>
          {error && <div className="px-3"><Alert>{error}</Alert></div>}
          {loose.length > 0 && <div className="px-2 py-1 border-b border-base-300">{loose.map(show)}</div>}
          {body}
        </>
      )}
      {!open && large && !file.viewed && (
        <div className="p-3 text-sm flex items-center gap-2">
          <span className="opacity-70">Large or generated file.</span>
          <Button onClick={() => setOpen(true)}>Show diff</Button>
        </div>
      )}
    </section>
  );
}
