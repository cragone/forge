import { useState } from "react";
import { sendJSON } from "../../api.js";
import Alert from "../../ui/Alert.jsx";
import Button from "../../ui/Button.jsx";
import Sheet from "../../ui/Sheet.jsx";

const strategies = [
  ["merge", "Merge commit", "Keeps every commit and adds a merge commit."],
  ["squash", "Squash", "Puts all the changes in one new commit."],
  ["ff-only", "Fast-forward", "Moves the base branch to the head. Refused if the base has new commits."],
];

// Merge is the button and its confirmation. head is the commit on screen: the
// server refuses to merge anything newer.
export default function Merge({ url, pull, head, csrf, unresolved, onMerged }) {
  const [open, setOpen] = useState(false);
  const [strategy, setStrategy] = useState("merge");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  const close = () => {
    setOpen(false);
    setError("");
  };
  const merge = async () => {
    setBusy(true);
    setError("");
    try {
      await sendJSON("POST", `${url}/merge`, { strategy, head_sha: head }, csrf);
      setOpen(false);
      onMerged();
    } catch (e) {
      setError(e.message);
    }
    setBusy(false);
  };

  return (
    <div className="my-3">
      <Button variant="primary" size="md" onClick={() => setOpen(true)}>Merge pull request</Button>
      {open && (
        <Sheet title={`Merge into ${pull.base}`} onClose={close}>
          <fieldset className="flex flex-col gap-1">
            <legend className="sr-only">How to merge</legend>
            {strategies.map(([value, label, about]) => (
              <label key={value} className="flex items-start gap-3 rounded-box border border-base-300 p-3 cursor-pointer">
                <input type="radio" name="strategy" className="radio radio-sm mt-0.5" checked={strategy === value} onChange={() => setStrategy(value)} />
                <span>
                  <span className="block text-sm font-semibold">{label}</span>
                  <span className="block text-xs opacity-70">{about}</span>
                </span>
              </label>
            ))}
          </fieldset>
          {unresolved > 0 && (
            <p className="text-sm text-warning-content bg-warning rounded-box px-3 py-2 mt-3">
              {unresolved} thread{unresolved === 1 ? " is" : "s are"} still unresolved.
            </p>
          )}
          {error && <Alert>{error}</Alert>}
          <div className="flex justify-end gap-2 mt-3">
            <Button size="md" onClick={close}>Cancel</Button>
            <Button variant="primary" size="md" disabled={busy} onClick={merge}>
              {busy ? "Merging…" : "Confirm merge"}
            </Button>
          </div>
        </Sheet>
      )}
    </div>
  );
}
