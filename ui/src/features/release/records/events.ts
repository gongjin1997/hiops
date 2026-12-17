import { useEffect, useRef, useState } from "react";
import { envApi } from "@/lib/env";
import { openStream } from "@/lib/request/stream";
import { enc } from "@/lib/request/client";
import type { ReleaseEvent } from "../api";
import type { Access } from "../catalog/access";
import { belongs } from "../catalog/data";
import L from "../catalog/messages.json";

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

export function merge(snapshot: ReleaseEvent[], stream: ReleaseEvent[]) {
  const unique = new Map<string, ReleaseEvent>();
  for (const event of [...snapshot, ...stream]) if (sequence(event.seq)) unique.set(event.seq, event);
  return [...unique.values()].sort((a, b) => compare(a.seq, b.seq));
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
    retry: () => {
      afterRef.current = sequence(initialAfter) ? initialAfter : "0";
      setStatus("");
      setItems([]);
      setAttempt(value => value + 1);
    },
  };
}
