import { useCallback, useEffect, useState } from "react";
import { getJSON } from "../api.js";

// useData loads JSON from url. reload fetches it again, keeping the old answer
// on screen until the new one arrives.
export function useData(url) {
  const [state, setState] = useState({});
  const [version, setVersion] = useState(0);
  useEffect(() => {
    let live = true;
    getJSON(url)
      .then((data) => live && setState({ url, data }))
      .catch((e) => live && setState({ url, error: e.message }));
    return () => {
      live = false;
    };
  }, [url, version]);
  const reload = useCallback(() => setVersion((v) => v + 1), []);
  return state.url === url ? { ...state, reload } : { reload };
}
