import { useEffect, useState } from "react";
import { api } from "./shared";

export const keyForRequest = () => Array.from(crypto.getRandomValues(new Uint8Array(16)), b => b.toString(16).padStart(2, "0")).join("");

export function useRead(path, revision = 0, interval = 0) {
  const [result, setResult] = useState(null);
  useEffect(() => {
    if (!path) return;
    const request = new AbortController();
    let timer;
    async function read() {
      try {
        const data = await api(path, { signal: request.signal });
        if (!request.signal.aborted) setResult({ path, revision, data });
      } catch (error) {
        if (!request.signal.aborted) setResult({ path, revision, error: error.message });
      }
      if (!request.signal.aborted && interval) timer = setTimeout(read, interval);
    }
    read();
    return () => { request.abort(); clearTimeout(timer); };
  }, [path, revision, interval]);
  return result?.path === path ? result : null;
}
