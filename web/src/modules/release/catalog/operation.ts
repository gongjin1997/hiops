import { useLayoutEffect, useRef, useState } from "react";
import type { Access } from "./access";
import { check, report } from "./data";

// Files and configuration contents stay in the drawer and never enter mutation caches.
export function useOperation(s: Access) {
  const pending = useRef<AbortController | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  useLayoutEffect(() => () => pending.current?.abort(), []);
  const run = async (work: (signal: AbortSignal) => Promise<void>, write = false) => {
    if (pending.current) return;
    const task = pending.current = new AbortController();
    setBusy(true);
    setError("");
    try {
      check(s, task.signal);
      await work(task.signal);
    } catch (err) {
      if (!task.signal.aborted) setError(report(err, write));
    } finally {
      if (!task.signal.aborted) {
        pending.current = null;
        setBusy(false);
      }
    }
  };
  return { busy, error, run };
}
