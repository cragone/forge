import { useEffect, useRef, useState } from "react";
import { sendJSON } from "../../api.js";
import { load, save } from "./drafts.js";

const maxLines = 100;

// useActions is every write a thread can do. user is "" for a reader.
export function useActions(url, session, draftKey, reload) {
  const send = async (method, path, body) => {
    const answer = await sendJSON(method, `${url}/${path}`, body, session.csrf_token);
    reload();
    return answer;
  };
  return {
    user: session?.user ?? "",
    draftKey,
    start: (body, anchor = {}) => send("POST", "threads", { body, ...anchor }),
    reply: (thread, body) => send("POST", `threads/${thread.id}/comments`, { body }),
    setResolved: (thread, resolved) => send("POST", `threads/${thread.id}/${resolved ? "resolve" : "unresolve"}`),
    edit: (comment, body) => send("PATCH", `comments/${comment.id}`, { body }),
    remove: (comment) => send("DELETE", `comments/${comment.id}`).catch((e) => window.alert(e.message)),
  };
}

// usePicker keeps the lines chosen for a new comment: { path, side, anchor,
// start, end, writing }. With a mouse, press on a line number and drag, or
// shift-click, and the form opens under the last line. With a finger, tap a
// line, tap another for a range, then ask to write.
export function usePicker(key, head, touch, enabled) {
  const [pick, setPick] = useState(() => {
    const saved = load(key);
    return saved && saved.head === head ? saved.pick : null;
  });
  useEffect(() => {
    const saved = load(key);
    if (head && saved?.head === head) setPick(saved.pick);
  }, [head]);
  // A form that is open comes back after a reload, with its draft.
  useEffect(() => {
    if (head) save(key, pick?.writing ? { head, pick } : null);
  }, [pick]);

  const drag = useRef(false);
  useEffect(() => {
    const up = () => {
      if (!drag.current) return;
      drag.current = false;
      setPick((p) => p && { ...p, writing: true });
    };
    window.addEventListener("mouseup", up);
    return () => window.removeEventListener("mouseup", up);
  }, []);

  const span = (p, n) => {
    const start = Math.min(p.anchor, n);
    return { ...p, start, end: Math.min(Math.max(p.anchor, n), start + maxLines - 1) };
  };
  const fresh = (path, side, n) => ({ path, side, anchor: n, start: n, end: n, writing: false });
  const same = (p, path, side) => p && p.path === path && p.side === side;

  const tap = (path, side, n) => {
    // Selecting text to copy is not a tap.
    if (String(window.getSelection())) return;
    setPick((p) => {
      if (!same(p, path, side) || p.writing) return fresh(path, side, n);
      return p.start === n && p.end === n ? null : span(p, n);
    });
  };

  // forFile is the picker DiffTable wants, for one file.
  const forFile = (file) => {
    const pathOf = (side) => (side === "old" ? file.old_path || file.path : file.path);
    return {
      selected: (side, n) => same(pick, pathOf(side), side) && n >= pick.start && n <= pick.end,
      keyboard: (side, n) => enabled && setPick({ ...fresh(pathOf(side), side, n), writing: true }),
      number: (side, n) => {
        if (!enabled) return {};
        if (touch) return { onClick: () => tap(pathOf(side), side, n) };
        return {
          onMouseDown: (e) => {
            if (e.button !== 0) return;
            e.preventDefault();
            drag.current = true;
            setPick((p) => (e.shiftKey && same(p, pathOf(side), side) ? span(p, n) : fresh(pathOf(side), side, n)));
          },
          onMouseEnter: () => drag.current && setPick((p) => (same(p, pathOf(side), side) ? span(p, n) : p)),
        };
      },
      code: (side, n) => (enabled && touch ? { onClick: () => tap(pathOf(side), side, n) } : {}),
    };
  };

  return { pick, setPick, forFile };
}
