import { useState } from "react";

const key = "forge.review.prefs";

// usePrefs keeps how the reader likes diffs, in this browser.
export function usePrefs() {
  const [prefs, setPrefs] = useState(() => {
    try {
      return { split: true, wrap: true, ignoreSpace: false, ...JSON.parse(localStorage.getItem(key)) };
    } catch {
      return { split: true, wrap: true, ignoreSpace: false };
    }
  });
  const set = (name, value) =>
    setPrefs((old) => {
      const next = { ...old, [name]: value };
      try {
        localStorage.setItem(key, JSON.stringify(next));
      } catch {
        // private browsing: the choice lasts for this page only
      }
      return next;
    });
  return [prefs, set];
}
