// A text field seeded from the URL that also writes itself back to the URL
// (the search page's ?q=). The field must not be reset by its own echo: the
// page writes ?q= after a pause in typing, and the route then hands the
// same value back as a new prop. Keying the page on ?q= did exactly that —
// it remounted the input mid-typing, dropping keystrokes and the caret. A
// URL change the field did not make (a link, the palette, back/forward)
// still reseeds it.
import { useCallback, useEffect, useRef, useState } from "react";

export interface UrlSeededQuery {
  query: string;
  setQuery: (query: string) => void;
  /** Record the value about to be written to the URL, so its echo is
   * recognised as ours rather than as an outside navigation. */
  markSynced: (query: string) => void;
}

export function useUrlSeededQuery(fromUrl: string): UrlSeededQuery {
  const [query, setQuery] = useState(fromUrl);
  const syncedRef = useRef(fromUrl);
  useEffect(() => {
    if (fromUrl === syncedRef.current) return;
    syncedRef.current = fromUrl;
    setQuery(fromUrl);
  }, [fromUrl]);
  const markSynced = useCallback((value: string) => {
    syncedRef.current = value;
  }, []);
  return { query, setQuery, markSynced };
}
