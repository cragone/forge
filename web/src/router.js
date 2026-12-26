import { useEffect, useState } from "react";

// navigate changes the URL without a page load and tells the router.
export function navigate(to) {
  if (window.location.pathname !== to) {
    window.history.pushState(null, "", to);
    window.dispatchEvent(new PopStateEvent("popstate"));
  }
}

// usePathname returns the current path and re-renders on navigation.
export function usePathname() {
  const [path, setPath] = useState(window.location.pathname);
  useEffect(() => {
    const onChange = () => setPath(window.location.pathname);
    window.addEventListener("popstate", onChange);
    return () => window.removeEventListener("popstate", onChange);
  }, []);
  return path;
}
