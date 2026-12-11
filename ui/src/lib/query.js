// 轻量级环境键控查询与变更钩子（带缓存失效、终态停轮询与后台切页暂停，DESIGN.md 8.5 & 9.4）。
import { useCallback, useEffect, useRef, useState } from "react";

const cacheStore = new Map();
const listeners = new Map();

function notifyKey(prefix) {
  for (const [k, fns] of listeners.entries()) {
    if (!prefix || k.startsWith(prefix)) {
      fns.forEach((fn) => fn());
    }
  }
}

export function invalidateQueries(prefix = "") {
  for (const key of cacheStore.keys()) {
    if (!prefix || key.startsWith(prefix)) {
      cacheStore.delete(key);
    }
  }
  notifyKey(prefix);
}

export function useQuery(key, fetcher, options = {}) {
  const { enabled = true, pollMs = 0, isTerminal } = options;
  const serializedKey = Array.isArray(key) ? JSON.stringify(key) : String(key || "");
  const [state, setState] = useState(() => {
    const cached = enabled && cacheStore.has(serializedKey) ? cacheStore.get(serializedKey) : undefined;
    return {
      data: cached,
      loading: enabled && cached === undefined,
      refreshing: false,
      error: null,
      updatedAt: cached !== undefined ? new Date() : null,
    };
  });

  const fetcherRef = useRef(fetcher);
  fetcherRef.current = fetcher;
  const terminalRef = useRef(isTerminal);
  terminalRef.current = isTerminal;
  const dataRef = useRef(state.data);
  dataRef.current = state.data;

  const run = useCallback(async (isRefresh = false) => {
    if (!enabled || !serializedKey) return;
    setState((prev) => ({
      ...prev,
      loading: !isRefresh && prev.data === undefined,
      refreshing: isRefresh || prev.data !== undefined,
      error: null,
    }));
    try {
      const result = await fetcherRef.current();
      cacheStore.set(serializedKey, result);
      setState({
        data: result,
        loading: false,
        refreshing: false,
        error: null,
        updatedAt: new Date(),
      });
    } catch (err) {
      setState((prev) => ({
        ...prev,
        loading: false,
        refreshing: false,
        error: err,
      }));
    }
  }, [enabled, serializedKey]);

  useEffect(() => {
    if (!enabled || !serializedKey) return undefined;
    run(false);
    if (!listeners.has(serializedKey)) listeners.set(serializedKey, new Set());
    const reload = () => run(true);
    listeners.get(serializedKey).add(reload);
    return () => {
      const set = listeners.get(serializedKey);
      if (set) {
        set.delete(reload);
        if (set.size === 0) listeners.delete(serializedKey);
      }
    };
  }, [enabled, serializedKey, run]);

  useEffect(() => {
    if (!enabled || !pollMs || pollMs < 1000) return undefined;
    const id = window.setInterval(() => {
      if (document.hidden) return;
      if (terminalRef.current && dataRef.current !== undefined && terminalRef.current(dataRef.current)) {
        return;
      }
      run(true);
    }, pollMs);
    return () => window.clearInterval(id);
  }, [enabled, pollMs, run]);

  const refetch = useCallback(() => run(true), [run]);
  return { ...state, refetch };
}

export function useMutation(fn, { onSuccess, onError } = {}) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState(null);

  const mutate = useCallback(async (...args) => {
    setBusy(true);
    setError(null);
    try {
      const res = await fn(...args);
      if (onSuccess) onSuccess(res, ...args);
      return res;
    } catch (err) {
      setError(err);
      if (onError) onError(err, ...args);
      throw err;
    } finally {
      setBusy(false);
    }
  }, [fn, onSuccess, onError]);

  return { mutate, busy, error, reset: () => setError(null) };
}
