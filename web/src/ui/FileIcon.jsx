// FileIcon is the folder or file picture beside a name. It is decorative: the
// name next to it must say what the entry is.
export default function FileIcon({ folder = false }) {
  return (
    <svg
      viewBox="0 0 16 16"
      className={`size-4 shrink-0 ${folder ? "text-warning" : "opacity-60"}`}
      fill={folder ? "currentColor" : "none"}
      stroke="currentColor"
      strokeLinejoin="round"
      aria-hidden="true"
    >
      {folder ? (
        <path d="M1.5 3.5h4.5l1.5 1.5h7v8h-13z" />
      ) : (
        <path d="M3.5 1.5h6l3 3v10h-9zM9.5 1.5v3h3" />
      )}
    </svg>
  );
}
