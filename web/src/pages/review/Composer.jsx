import { useState } from "react";
import Alert from "../../ui/Alert.jsx";
import Button from "../../ui/Button.jsx";
import TextArea from "../../ui/TextArea.jsx";
import { useDraft } from "./drafts.js";

// Composer writes one comment. The draft is kept under draftKey until it is
// sent; onSubmit may throw, and then the text stays.
export default function Composer({ draftKey, label, submit = "Comment", initial = "", onSubmit, onCancel, autoFocus }) {
  const [text, setText] = useDraft(draftKey, initial);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  const send = async () => {
    if (!text.trim() || busy) return;
    setBusy(true);
    setError("");
    try {
      await onSubmit(text);
      setText(initial);
    } catch (e) {
      setError(e.message);
    }
    setBusy(false);
  };

  return (
    <div className="flex flex-col gap-2 font-sans">
      {error && <Alert>{error}</Alert>}
      <TextArea label={label} value={text} onChange={setText} onSubmit={send} onCancel={onCancel} autoFocus={autoFocus} />
      <div className="flex justify-end gap-2">
        {onCancel && <Button onClick={onCancel}>Cancel</Button>}
        <Button variant="primary" disabled={busy || !text.trim()} onClick={send}>{submit}</Button>
      </div>
    </div>
  );
}
