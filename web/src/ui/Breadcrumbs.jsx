import Link from "./Link.jsx";

// Breadcrumbs is a path bar. items is [{ label, to }], outermost first. The
// last item is where you are, so it is text and not a link.
export default function Breadcrumbs({ items }) {
  return (
    <nav aria-label="Path" className="min-w-0">
      <ol className="flex flex-wrap items-center gap-1 font-mono text-sm">
        {items.map((item, i) => {
          const last = i === items.length - 1;
          return (
            <li key={item.to} className="flex items-center gap-1 break-all">
              {i > 0 && <span className="opacity-40" aria-hidden="true">/</span>}
              {last ? (
                <span className="font-semibold" aria-current="page">{item.label}</span>
              ) : (
                <Link to={item.to} className="link-hover">{item.label}</Link>
              )}
            </li>
          );
        })}
      </ol>
    </nav>
  );
}
