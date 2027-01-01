import { useEffect, useRef } from "react";

// Sheet is the shared dialog: a sheet from the bottom on a phone, a centered box
// on a wide screen. It is a native <dialog>, so focus stays inside and Escape
// closes it. Mount it to open it. On a phone it sits above the on-screen
// keyboard.
export default function Sheet({ title, onClose, children }) {
  const ref = useRef(null);

  useEffect(() => {
    const dialog = ref.current;
    dialog.showModal();
    // The dialog focuses its first control. A field that asks for focus wins.
    dialog.querySelector("[data-autofocus]")?.focus();
    const view = window.visualViewport;
    const lift = () => {
      const hidden = Math.max(0, window.innerHeight - view.height - view.offsetTop);
      dialog.style.paddingBottom = `${hidden}px`;
    };
    view?.addEventListener("resize", lift);
    view?.addEventListener("scroll", lift);
    return () => {
      view?.removeEventListener("resize", lift);
      view?.removeEventListener("scroll", lift);
      dialog.close();
    };
  }, []);

  return (
    <dialog
      ref={ref}
      aria-label={title}
      className="modal modal-bottom sm:modal-middle"
      onCancel={(e) => {
        e.preventDefault();
        onClose();
      }}
      onClick={(e) => e.target === ref.current && onClose()}
    >
      <div className="modal-box max-h-[80dvh] p-4">
        <div className="flex items-center justify-between gap-2 mb-2">
          <h2 className="font-semibold">{title}</h2>
          <button type="button" className="btn btn-ghost btn-square" aria-label="Close" onClick={onClose}>✕</button>
        </div>
        {children}
      </div>
    </dialog>
  );
}
