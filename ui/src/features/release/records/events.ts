import { useCallback, useEffect, useRef, useState } from "react";
import { envApi } from "@/lib/env";
import { openStream } from "@/lib/request/stream";
import { api, enc } from "@/lib/request/client";
import { isApiError } from "@/lib/request/errors";
import type { ReleaseEvent } from "../api";
import type { Access } from "../catalog/access";
import { belongs } from "../catalog/data";
import L from "../catalog/messages.json";

/** 服务端 GET /releases/{id} 的 loadReleaseEvents 快照上限（internal/release/releases.go）。 */
export const SNAPSHOT_EVENT_LIMIT = 500;

const sequence = (seq: string) => typeof seq === "string" && /^[1-9]\d{0,18}$/.test(seq);
const compare = (a: string, b: string) => a.length - b.length || (a === b ? 0 : a < b ? -1 : 1);

export function progress(data: unknown, seq: string, env: string, id: string) {
  const item = data as ReleaseEvent & { projectId?: string; releaseId?: string };
  if (!belongs(item, env) || (item.releaseId !== undefined && item.releaseId !== id) ||
    !sequence(seq) || seq !== item.seq || typeof item.message !== "string" || typeof item.kind !== "string" ||
    typeof item.status !== "string") throw new Error(L.streamError);
  return item;
}

export function latestSeq(events: ReleaseEvent[]): string {
  let max = "0";
  for (const event of events) {
    if (sequence(event.seq) && compare(event.seq, max) > 0) max = event.seq;
  }
  return max;
}

export function earliestSeq(events: ReleaseEvent[]): string {
  let min = "";
  for (const event of events) {
    if (sequence(event.seq) && (!min || compare(event.seq, min) < 0)) min = event.seq;
  }
  return min || "0";
}

export function merge(...groups: ReleaseEvent[][]) {
  const unique = new Map<string, ReleaseEvent>();
  for (const group of groups) {
    for (const event of group) if (sequence(event.seq)) unique.set(event.seq, event);
  }
  return [...unique.values()].sort((a, b) => compare(a.seq, b.seq));
}

interface EventBatchResponse {
  items?: unknown;
  next?: unknown;
  latest?: unknown;
  hasMore?: unknown;
}

export function parseEventBatch(data: unknown, after: string, env: string, id: string) {
  const raw = data as EventBatchResponse | null | undefined;
  if (!raw || typeof raw !== "object" || !Array.isArray(raw.items) || typeof raw.hasMore !== "boolean") {
    throw new Error(L.streamError);
  }
  if (raw.next !== "0" && (typeof raw.next !== "string" || !sequence(raw.next))) {
    throw new Error(L.streamError);
  }
  const items: ReleaseEvent[] = [];
  let prev = after;
  for (const entry of raw.items) {
    const candidate = entry as { seq?: unknown };
    const seq = typeof candidate?.seq === "string" ? candidate.seq : "";
    const item = progress(entry, seq, env, id);
    if (prev !== "0" && compare(item.seq, prev) <= 0) throw new Error(L.streamError);
    prev = item.seq;
    items.push(item);
  }
  const expectedNext = items.length > 0 ? items[items.length - 1]!.seq : after;
  if (raw.next !== expectedNext || (items.length === 0 && raw.hasMore)) {
    throw new Error(L.streamError);
  }
  return { items, next: raw.next, hasMore: raw.hasMore };
}

/**
 * 按需有界回看早期发布事件：复用原非流式 GET /releases/{id}/events?after= 接口（每次最多 100 条），
 * 仅在快照命中 500 条上限且尚未与快照最早 seq 衔接时由用户显式触发，不做无界自动回拉。
 */
export function useEarlierEvents(s: Access, id: string, snapshotEvents: ReleaseEvent[]) {
  const [items, setItems] = useState<ReleaseEvent[]>([]);
  const [cursor, setCursor] = useState("0");
  const [exhausted, setExhausted] = useState(false);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<"" | "denied" | "error">("");
  const ctrlRef = useRef<AbortController | null>(null);
  const cursorRef = useRef("0");
  const loadingRef = useRef(false);

  const earliest = earliestSeq(snapshotEvents);
  const maybeTruncated = snapshotEvents.length >= SNAPSHOT_EVENT_LIMIT && sequence(earliest);
  const bridged = sequence(cursor) && sequence(earliest) && compare(cursor, earliest) >= 0;
  const canLoad = maybeTruncated && !exhausted && !bridged;
  const complete = maybeTruncated && (exhausted || bridged);

  useEffect(() => {
    return () => {
      ctrlRef.current?.abort();
      ctrlRef.current = null;
      loadingRef.current = false;
    };
  }, [s, id]);

  const clear = useCallback(() => {
    ctrlRef.current?.abort();
    ctrlRef.current = null;
    loadingRef.current = false;
    cursorRef.current = "0";
    setItems([]);
    setCursor("0");
    setExhausted(false);
    setLoading(false);
    setError("");
  }, []);

  const load = useCallback(async () => {
    if (loadingRef.current || !canLoad) return;
    if (!s.current()) {
      ctrlRef.current?.abort();
      setItems([]);
      setError("denied");
      return;
    }
    ctrlRef.current?.abort();
    const ctrl = new AbortController();
    ctrlRef.current = ctrl;
    loadingRef.current = true;
    setLoading(true);
    setError("");
    const after = cursorRef.current;
    try {
      const res = await api.get<EventBatchResponse>(envApi(s.env, "/releases/" + enc(id) + "/events"), {
        query: { after },
        signal: ctrl.signal,
        expectedStatus: 200,
      });
      if (ctrl.signal.aborted) return;
      if (!s.current()) {
        setItems([]);
        setError("denied");
        return;
      }
      const batch = parseEventBatch(res, after, s.env, id);
      cursorRef.current = batch.next;
      setCursor(batch.next);
      if (batch.items.length > 0) setItems((prev) => merge(prev, batch.items));
      if (!batch.hasMore || batch.items.length === 0) setExhausted(true);
    } catch (err) {
      if (ctrl.signal.aborted) return;
      if (!s.current() || (isApiError(err) && [401, 403, 404].includes(err.status))) {
        setItems([]);
        setError("denied");
      } else {
        setError("error");
      }
    } finally {
      if (ctrlRef.current === ctrl) {
        ctrlRef.current = null;
        loadingRef.current = false;
        setLoading(false);
      }
    }
  }, [s, id, canLoad]);

  return {
    items,
    loaded: items.length,
    loading,
    error,
    canLoad,
    complete,
    maybeTruncated,
    load,
    clear,
  };
}

export function useProgress(s: Access, id: string, enabled: boolean, initialAfter = "0") {
  const [status, setStatus] = useState("");
  const [items, setItems] = useState<ReleaseEvent[]>([]);
  const [attempt, setAttempt] = useState(0);
  const afterRef = useRef("0");
  if (sequence(initialAfter) && compare(initialAfter, afterRef.current) > 0) {
    afterRef.current = initialAfter;
  }

  useEffect(() => {
    if (!enabled) {
      // 终态停止 SSE 连接并清除进行中状态文案，保留已收事件与历史合并（DESIGN.md 8.5）
      setStatus(prev => (prev === L.live || prev === L.reconnect ? "" : prev));
      return;
    }
    let source: (() => void) | undefined;
    let timer = 0;
    let stopped = false;
    const close = () => {
      clearTimeout(timer);
      source?.();
      source = undefined;
    };
    const deny = (message: string) => {
      stopped = true;
      close();
      setItems([]);
      setStatus(message);
    };
    const connect = () => {
      if (document.hidden || stopped) return;
      if (!s.current()) return deny(L.denied);
      const path = envApi(s.env, "/releases/" + enc(id) + "/events");
      let opened = false;
      const current = source = openStream(path, {
        query: { stream: 1, after: afterRef.current },
        events: ["progress", "revoked"],
        onOpen: () => {
          if (current !== source) return;
          opened = true;
          setStatus(L.live);
        },
        onEvent: event => {
          if (current !== source) return;
          if (!s.current() || event.type === "revoked") return deny(L.denied);
          if (event.type !== "progress") return;
          try {
            const item = progress(event.data, event.id, s.env, id);
            if (compare(item.seq, afterRef.current) <= 0) return;
            afterRef.current = item.seq;
            setItems(previous => [...previous, item]);
          } catch { deny(L.streamError); }
        },
        onError: () => {
          if (current !== source) return;
          if (!opened) return deny(L.streamError);
          close();
          setStatus(L.reconnect);
          timer = window.setTimeout(connect, 2500);
        },
      });
    };
    // The release handler expects "after" on explicit reopen, including when a hidden tab returns.
    const visibility = () => { close(); connect(); };
    document.addEventListener("visibilitychange", visibility);
    connect();
    return () => {
      stopped = true;
      close();
      document.removeEventListener("visibilitychange", visibility);
    };
  }, [s, id, enabled, attempt]);
  return {
    status,
    items,
    retry: (nextAfter?: string) => {
      const seed = nextAfter ?? initialAfter;
      afterRef.current = sequence(seed) ? seed : "0";
      setStatus("");
      setItems([]);
      setAttempt(value => value + 1);
    },
  };
}
