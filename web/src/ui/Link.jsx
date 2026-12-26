import { navigate } from "../router.js";

// Link navigates inside the app without a page load. Plain href still works
// for middle-click and copy-link.
export default function Link({ to, className = "", children }) {
  const onClick = (e) => {
    if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    e.preventDefault();
    navigate(to);
  };
  return (
    <a href={to} onClick={onClick} className={`link ${className}`.trim()}>
      {children}
    </a>
  );
}
