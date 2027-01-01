import { useEffect, useState } from "react";
import Alert from "../../ui/Alert.jsx";
import Button from "../../ui/Button.jsx";
import Composer from "./Composer.jsx";

// lineLabel says which lines a thread is about, where they are now.
export function lineLabel(thread) {
  if (!thread.path) return "Pull request";
  const at = thread.current || thread;
  const lines = at.start_line === at.line ? `line ${at.line}` : `lines ${at.start_line}–${at.line}`;
  return `${at.path}, ${lines}${thread.side === "old" ? " (before)" : ""}`;
}

function when(value) {
  return new Date(value).toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" });
}

function Comment({ comment, actions }) {
  const [editing, setEditing] = useState(false);
  const mine = actions.user === comment.author;
  return (
    <li className="px-3 py-2 border-t border-base-300 first:border-t-0">
      <div className="flex flex-wrap items-center gap-2 text-xs">
        <span className="font-semibold">{comment.author}</span>
        <span className="opacity-60">{when(comment.created_at)}</span>
        {comment.updated_at !== comment.created_at && <span className="opacity-60">edited</span>}
        {mine && !editing && (
          <span className="ml-auto flex">
            <button type="button" className="btn btn-ghost btn-xs min-h-11 lg:min-h-6" onClick={() => setEditing(true)}>Edit</button>
            <button type="button" className="btn btn-ghost btn-xs min-h-11 lg:min-h-6" onClick={() => window.confirm("Delete this comment?") && actions.remove(comment)}>Delete</button>
          </span>
        )}
      </div>
      {editing ? (
        <Composer
          draftKey={`${actions.draftKey}.edit.${comment.id}`}
          label="Edit comment"
          submit="Save"
          initial={comment.body}
          autoFocus
          onCancel={() => setEditing(false)}
          onSubmit={async (body) => {
            await actions.edit(comment, body);
            setEditing(false);
          }}
        />
      ) : (
        <p className="whitespace-pre-wrap [overflow-wrap:anywhere] text-sm mt-1">{comment.body}</p>
      )}
    </li>
  );
}

// Thread is one conversation. A resolved thread is one line until opened.
// actions is null-user safe: a reader who is not signed in can only read.
// place shows where the thread is, and onJump, when set, goes there. focused
// opens it. anchor gives it the element id that jumps look for.
export default function Thread({ thread, actions, place = false, onJump, focused = false, anchor = true }) {
  const [open, setOpen] = useState(!thread.resolved);
  const [replying, setReplying] = useState(false);
  const [error, setError] = useState("");
  useEffect(() => setOpen(!thread.resolved), [thread.resolved]);
  useEffect(() => {
    if (focused) setOpen(true);
  }, [focused]);

  const toggleResolved = async () => {
    setError("");
    try {
      await actions.setResolved(thread, !thread.resolved);
    } catch (e) {
      setError(e.message);
    }
  };

  return (
    <article
      id={anchor ? `thread-${thread.id}` : undefined}
      data-thread={thread.id}
      className={`my-1 rounded-box border bg-base-100 font-sans text-left whitespace-normal ${focused ? "border-primary ring-2 ring-primary" : "border-base-300"}`}
    >
      <header className="flex flex-wrap items-center gap-2 px-3 py-1 bg-base-200 rounded-t-box text-xs">
        <button type="button" className="flex-1 min-w-0 flex items-center gap-2 text-left min-h-11 lg:min-h-7" aria-expanded={open} onClick={() => setOpen(!open)}>
          <span>{open ? "▾" : "▸"}</span>
          {thread.resolved ? (
            <span className="badge badge-success badge-sm">Resolved by {thread.resolved_by}</span>
          ) : (
            <span className="badge badge-warning badge-sm">Open</span>
          )}
          {thread.outdated && <span className="badge badge-ghost badge-sm">Outdated</span>}
          <span className="truncate opacity-70">
            {place || thread.outdated ? lineLabel(thread) : !open && thread.comments[0]?.body}
          </span>
        </button>
        {onJump && <button type="button" className="btn btn-ghost btn-xs min-h-11 lg:min-h-6" onClick={() => onJump(thread)}>Go to</button>}
        <a className="link opacity-60" href={`#t=${thread.id}`} aria-label="Link to this thread">#</a>
      </header>
      {open && (
        <>
          {thread.outdated && (
            <pre className="overflow-x-auto bg-base-200/60 border-b border-base-300 px-3 py-1 text-xs opacity-80" aria-label="The code this was written on">
              {thread.snippet}
            </pre>
          )}
          <ul>
            {thread.comments.map((c) => (
              <Comment key={c.id} comment={c} actions={actions} />
            ))}
          </ul>
          {error && <div className="px-3"><Alert>{error}</Alert></div>}
          {actions.user && (
            <footer className="border-t border-base-300 p-2">
              {replying ? (
                <Composer
                  draftKey={`${actions.draftKey}.reply.${thread.id}`}
                  label="Reply"
                  submit="Reply"
                  autoFocus
                  onCancel={() => setReplying(false)}
                  onSubmit={async (body) => {
                    await actions.reply(thread, body);
                    setReplying(false);
                  }}
                />
              ) : (
                <div className="flex gap-2">
                  <button type="button" className="input input-sm flex-1 text-left opacity-60 min-h-11 lg:min-h-8" onClick={() => setReplying(true)}>Reply…</button>
                  <Button onClick={toggleResolved}>{thread.resolved ? "Reopen" : "Resolve"}</Button>
                </div>
              )}
            </footer>
          )}
        </>
      )}
    </article>
  );
}
