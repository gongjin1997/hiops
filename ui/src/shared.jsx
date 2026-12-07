import React, { useEffect, useId, useRef } from "react";
import { X } from "lucide-react";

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
  const r = await fetch("/liveops/api/v1" + path, init);
  const data = await r.json().catch(() => ({}));
  if (!r.ok) {
    const e = new Error(data.error || data.message || "请求失败 " + r.status);
    e.status = r.status;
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
