// TextArea is the shared multi-line input. Ctrl+Enter (Cmd+Enter on a Mac)
// calls onSubmit, and Escape calls onCancel.
export default function TextArea({ label, value, onChange, onSubmit, onCancel, autoFocus = false, rows = 3 }) {
  return (
    <textarea
      aria-label={label}
      placeholder={label}
      className="textarea w-full font-sans text-base sm:text-sm"
      rows={rows}
      value={value}
      autoFocus={autoFocus}
      data-autofocus={autoFocus || undefined}
      onChange={(e) => onChange(e.target.value)}
      onKeyDown={(e) => {
        if (e.key === "Enter" && (e.ctrlKey || e.metaKey)) {
          e.preventDefault();
          onSubmit?.();
        } else if (e.key === "Escape" && onCancel) {
          e.preventDefault();
          onCancel();
        }
      }}
    />
  );
}
