import React, { useEffect, useId, useRef } from "react";
import { X } from "lucide-react";

export function readCSRFCookie() {
  if (typeof document === "undefined") return "";
  const match = document.cookie.match(/(?:^|;\s*)hiops_csrf=([^;]+)/);
  return match ? decodeURIComponent(match[1]) : "";
}

if (typeof window !== "undefined" && !window.__hiopsCSRFInstalled) {
  window.__hiopsCSRFInstalled = true;
  const origFetch = window.fetch.bind(window);
  window.fetch = function (input, init) {
    const method = ((init && init.method) || (input instanceof Request ? input.method : "GET") || "GET").toUpperCase();
    if (method !== "GET" && method !== "HEAD" && method !== "OPTIONS") {
      const token = readCSRFCookie();
      if (token) {
        try {
          const url = new URL(input instanceof Request ? input.url : input, window.location.href);
          if (url.origin === window.location.origin) {
            const headers = new Headers((init && init.headers) || (input instanceof Request ? input.headers : undefined));
            if (!headers.has("X-CSRF-Token")) headers.set("X-CSRF-Token", token);
            init = { ...init, headers };
          }
        } catch {
          // ignore malformed URL
        }
      }
    }
    return origFetch(input, init);
  };
}

export function errorMessage(data, fallback) {
  if (data && typeof data === "object") {
    if (data.error && typeof data.error === "object" && data.error.message) return data.error.message;
    if (typeof data.error === "string" && data.error) return data.error;
    if (typeof data.msg === "string" && data.msg) return data.msg;
    if (typeof data.message === "string" && data.message) return data.message;
  }
  return fallback;
}

export async function api(path, options = {}) {
  const init = {
    credentials: "same-origin",
    ...options,
    headers: { ...options.headers },
  };
  if (options.body && !(options.body instanceof FormData)) {
    init.body = JSON.stringify(options.body);
    init.headers["Content-Type"] = "application/json";
  }
  const r = await fetch("/api/v1" + path, init);
  const data = await r.json().catch(() => ({}));
  if (!r.ok) {
    const e = new Error(errorMessage(data, "请求失败 " + r.status));
    e.status = r.status;
    if (data?.error && typeof data.error === "object") {
      e.code = data.error.code;
      e.details = data.error.details;
    }
    throw e;
  }
  return data;
}

export function Modal({ title, close, children, className }) {
  const ref = useRef(null);
  const titleId = useId();
  useEffect(() => {
    const d = ref.current;
    const opener = document.activeElement;
    d.showModal();
    return () => {
      d.close();
      if (opener instanceof HTMLElement && opener.isConnected) {
        opener.focus({ preventScroll: true });
      }
    };
  }, []);
  return (
    <dialog
      ref={ref}
      className={className}
      aria-labelledby={titleId}
      onCancel={(e) => {
        e.preventDefault();
        close();
      }}
      onClick={(e) => {
        if (e.target === ref.current) close();
      }}
    >
      <div className="modal">
        <header>
          <h2 id={titleId}>{title}</h2>
          <button aria-label="关闭" className="icon" onClick={close}>
            <X size={19} />
          </button>
        </header>
        {children}
      </div>
    </dialog>
  );
}
export function Field({ label, children }) {
  return (
    <label className="field">
      <span>{label}</span>
      {children}
    </label>
  );
}
