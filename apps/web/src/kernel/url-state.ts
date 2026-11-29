// SPDX-License-Identifier: AGPL-3.0-only

import { useEffect, useRef, useState } from "react";
import { useSearchParams } from "react-router";

/** Query parameters of the page: `set` writes or clears (null, "") several at once. */
export function useParam() {
  const [params, setParams] = useSearchParams();
  return {
    params,
    set: (values: Record<string, string | null>, replace = false) =>
      setParams(
        (p) => {
          for (const [k, v] of Object.entries(values)) {
            if (v) p.set(k, v);
            else p.delete(k);
          }
          return p;
        },
        { replace },
      ),
  };
}

/**
 * A search box kept in query parameter `key`: returns the box text, its setter and the applied value.
 * The URL follows the box after a pause (replacing the history entry); a URL changed from outside
 * (back button, link) wins.
 */
export function useDebouncedParam(key = "q", ms = 300) {
  const { params, set } = useParam();
  const applied = params.get(key) ?? "";
  const [text, setText] = useState(applied);
  const [last, setLast] = useState(applied);
  if (applied !== last) {
    setLast(applied);
    if (applied !== text.trim()) setText(applied);
  }
  const timer = useRef<ReturnType<typeof setTimeout>>(undefined);
  useEffect(() => () => clearTimeout(timer.current), []);
  const change = (v: string) => {
    setText(v);
    clearTimeout(timer.current);
    timer.current = setTimeout(() => set({ [key]: v.trim() || null }, true), ms);
  };
  return [text, change, applied] as const;
}
