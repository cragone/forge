import { useEffect, useState } from "react";

// Unsent text is kept in this browser, so a reload does not lose it.
export function load(key) {
  try {
    return JSON.parse(localStorage.getItem(key));
  } catch {
    return null;
  }
}

export function save(key, value) {
  try {
    if (value) localStorage.setItem(key, JSON.stringify(value));
    else localStorage.removeItem(key);
  } catch {
    // private browsing or a full store: the text lasts for this page only
  }
}

export function useDraft(key, initial = "") {
  const [text, setText] = useState(() => load(key) ?? initial);
  useEffect(() => save(key, text === initial ? "" : text), [key, text, initial]);
  return [text, setText];
}
