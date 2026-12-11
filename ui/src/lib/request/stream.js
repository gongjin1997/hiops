// 统一 SSE 事件流订阅（支持断线重连与页面切入后台自动暂停，DESIGN.md 8.5 & 9.4）。

export function subscribeEventStream(path, { onEvent, onError, onOpen, enabled = true } = {}) {
  if (!enabled || typeof window === "undefined" || typeof EventSource === "undefined") {
    return () => {};
  }
  const url = path.startsWith("/api/v1") ? path : `/api/v1${path.startsWith("/") ? path : `/${path}`}`;
  let source = null;
  let closed = false;

  function connect() {
    if (closed || source) return;
    source = new EventSource(url, { withCredentials: true });
    source.onopen = () => {
      if (onOpen) onOpen();
    };
    source.onmessage = (ev) => {
      if (!onEvent) return;
      try {
        onEvent({ id: ev.lastEventId, type: ev.type || "message", data: JSON.parse(ev.data) });
      } catch {
        onEvent({ id: ev.lastEventId, type: ev.type || "message", data: ev.data });
      }
    };
    source.onerror = (err) => {
      if (onError) onError(err);
    };
  }

  function disconnect() {
    if (source) {
      source.close();
      source = null;
    }
  }

  function onVisibility() {
    if (document.hidden) disconnect();
    else connect();
  }

  connect();
  document.addEventListener("visibilitychange", onVisibility);

  return () => {
    closed = true;
    document.removeEventListener("visibilitychange", onVisibility);
    disconnect();
  };
}
