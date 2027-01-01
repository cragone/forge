import { useState } from "react";

const marks = {
  added: ["A", "text-success"],
  removed: ["D", "text-error"],
  renamed: ["R", "text-info"],
  copied: ["C", "text-info"],
};

// buildTree nests files by folder, joining folders that hold only one folder.
function buildTree(files) {
  const root = { folders: new Map(), files: [] };
  for (const file of files) {
    const parts = file.path.split("/");
    let node = root;
    for (const part of parts.slice(0, -1)) {
      if (!node.folders.has(part)) node.folders.set(part, { folders: new Map(), files: [] });
      node = node.folders.get(part);
    }
    node.files.push({ file, label: parts[parts.length - 1] });
  }
  return root;
}

// treeOrder sorts paths the way the tree shows them: folders before files, so
// moving to the next file goes down the list.
export function treeOrder(a, b) {
  const x = a.path.split("/");
  const y = b.path.split("/");
  for (let i = 0; ; i++) {
    const xFile = i === x.length - 1;
    const yFile = i === y.length - 1;
    if (xFile !== yFile) return xFile ? 1 : -1;
    if (x[i] !== y[i] || xFile) return x[i] < y[i] ? -1 : x[i] > y[i] ? 1 : 0;
  }
}

// FileTree lists the changed files. badge(file) adds a note to a row.
export default function FileTree({ files, current, onPick, badge }) {
  const [filter, setFilter] = useState("");
  // files arrive in treeOrder, which buildTree keeps.
  const shown = files.filter((f) => f.path.toLowerCase().includes(filter.toLowerCase()));

  const folder = (node) => (
    <ul>
      {[...node.folders].map(([name, child]) => {
        let label = name;
        while (!child.files.length && child.folders.size === 1) {
          const [[next, only]] = child.folders;
          label += `/${next}`;
          child = only;
        }
        return (
          <li key={label}>
            <div className="text-xs opacity-60 py-1 break-all">{label}/</div>
            <div className="pl-2 border-l border-base-300">{folder(child)}</div>
          </li>
        );
      })}
      {node.files.map(({ file, label }) => {
        const [mark, color] = marks[file.status] || ["M", "text-warning"];
        return (
          <li key={file.path}>
            <button
              type="button"
              onClick={() => onPick(file.path)}
              aria-current={current === file.path ? "true" : undefined}
              className={`flex w-full items-center gap-2 rounded px-1 text-left text-sm min-h-11 lg:min-h-7 hover:bg-base-200 ${current === file.path ? "bg-base-200 font-semibold" : ""} ${file.viewed ? "opacity-50" : ""}`}
            >
              <span className={`font-mono text-xs ${color}`} title={file.status}>{mark}</span>
              <span className="flex-1 break-all">{label}</span>
              {badge?.(file)}
              {file.viewed && <span title="Viewed">✓</span>}
              <span className="font-mono text-xs whitespace-nowrap">
                <span className="text-success">+{file.additions}</span> <span className="text-error">−{file.deletions}</span>
              </span>
            </button>
          </li>
        );
      })}
    </ul>
  );

  return (
    <nav aria-label="Changed files">
      <input
        type="search"
        aria-label="Filter files"
        placeholder="Filter files"
        className="input input-sm w-full mb-2"
        value={filter}
        onChange={(e) => setFilter(e.target.value)}
      />
      {shown.length ? folder(buildTree(shown)) : <p className="text-sm opacity-70">No files match.</p>}
    </nav>
  );
}
