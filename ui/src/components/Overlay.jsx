// 对话框、抽屉、L2/L3 分级危险确认框、下拉菜单与全局 Toast（DESIGN.md 5.19–5.22 & 5.25）。
import React, { createContext, useCallback, useContext, useEffect, useId, useRef, useState } from "react";
import { Button, Icon, IconButton } from "./Button";
import { Tag } from "./Badge";
import { Input } from "./Form";

const ToastContext = createContext(null);

export function ToastProvider({ children }) {
  const [items, setItems] = useState([]);

  const push = useCallback((message, tone = "info") => {
    const id = `${Date.now()}-${Math.random().toString(36).slice(2, 7)}`;
    setItems((prev) => {
      if (prev.some((t) => t.message === message && t.tone === tone)) return prev;
      return [...prev.slice(-2), { id, message, tone }];
    });
    const ttl = tone === "error" || tone === "warning" ? 5000 : 3000;
    window.setTimeout(() => {
      setItems((prev) => prev.filter((t) => t.id !== id));
    }, ttl);
  }, []);

  const toast = {
    success: (m) => push(m, "success"),
    error: (m) => push(m, "error"),
    warning: (m) => push(m, "warning"),
    info: (m) => push(m, "info"),
  };

  const iconMap = { success: "check-circle", error: "x-circle", warning: "warn", info: "info" };

  return (
    <ToastContext.Provider value={toast}>
      {children}
      <div className="toast-stack" aria-live="polite">
        {items.map((t) => (
          <div key={t.id} className="toast" role={t.tone === "error" ? "alert" : "status"}>
            <Icon name={iconMap[t.tone] || "info"} size={16} />
            <span>{t.message}</span>
          </div>
        ))}
      </div>
    </ToastContext.Provider>
  );
}

export function useToast() {
  return useContext(ToastContext) || { success: () => {}, error: () => {}, warning: () => {}, info: () => {} };
}

export function Modal({ open = true, title, size = "md", onClose, footer, busy = false, icon, children }) {
  const titleId = useId();
  useEffect(() => {
    if (!open) return undefined;
    const onKey = (e) => {
      if (e.key === "Escape" && !busy && onClose) onClose();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [open, busy, onClose]);

  if (!open) return null;
  const sizeCls = size === "sm" ? "sm" : size === "lg" ? "lg" : size === "xl" ? "xl" : "";
  return (
    <>
      <div className="mask" onClick={() => !busy && onClose && onClose()} />
      <div className={`modal ${sizeCls}`.trim()} role="dialog" aria-modal="true" aria-labelledby={titleId}>
        <div className="modal-head">
          {icon ? <Icon name={icon} size={20} /> : null}
          <span id={titleId}>{title}</span>
          {onClose ? <IconButton icon="close" label="关闭" className="close" disabled={busy} onClick={onClose} /> : null}
        </div>
        <div className="modal-body">{children}</div>
        {footer ? <div className="modal-foot">{footer}</div> : null}
      </div>
    </>
  );
}

export function Drawer({ open = true, title, size = "md", onClose, footer, busy = false, children }) {
  const titleId = useId();
  useEffect(() => {
    if (!open) return undefined;
    const onKey = (e) => {
      if (e.key === "Escape" && !busy && onClose) onClose();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [open, busy, onClose]);

  if (!open) return null;
  return (
    <>
      <div className="mask" onClick={() => !busy && onClose && onClose()} />
      <div className={`drawer ${size === "sm" ? "sm" : ""}`.trim()} role="dialog" aria-modal="true" aria-labelledby={titleId}>
        <div className="drawer-head">
          <span id={titleId}>{title}</span>
          {onClose ? <IconButton icon="close" label="关闭" className="close" disabled={busy} onClick={onClose} /> : null}
        </div>
        <div className="drawer-body">{children}</div>
        {footer ? <div className="drawer-foot">{footer}</div> : null}
      </div>
    </>
  );
}

export function ConfirmDanger({
  open,
  title,
  description,
  confirmLabel = "确认删除",
  confirmText, // L3 要求输入该文本才能确认（DESIGN.md 5.21）
  productionEnvName, // 若在生产环境执行，在标题上方显示红色生产标签
  busy = false,
  onConfirm,
  onClose,
}) {
  const [typed, setTyped] = useState("");
  useEffect(() => {
    if (!open) setTyped("");
  }, [open]);

  const matched = !confirmText || typed === confirmText;
  return (
    <Modal
      open={open}
      size="sm"
      icon="warn"
      title={title}
      busy={busy}
      onClose={onClose}
      footer={(
        <>
          <Button onClick={onClose} disabled={busy}>取消</Button>
          <Button variant="danger" loading={busy} disabled={!matched} onClick={onConfirm}>
            {confirmLabel}
          </Button>
        </>
      )}
    >
      <div className="col" style={{ gap: 12 }}>
        {productionEnvName ? (
          <div><Tag tone="error">生产 · {productionEnvName}</Tag></div>
        ) : null}
        <p>{description}</p>
        {confirmText ? (
          <div className="field">
            <label>
              请输入 <strong>{confirmText}</strong> 以确认操作
            </label>
            <Input
              value={typed}
              placeholder={confirmText}
              onChange={(e) => setTyped(e.target.value)}
            />
          </div>
        ) : null}
      </div>
    </Modal>
  );
}

export function PopoverMenu({ trigger, items = [], align = "right" }) {
  const [open, setOpen] = useState(false);
  const wrapRef = useRef(null);

  useEffect(() => {
    if (!open) return undefined;
    const onDocClick = (e) => {
      if (wrapRef.current && !wrapRef.current.contains(e.target)) setOpen(false);
    };
    const onKey = (e) => {
      if (e.key === "Escape") setOpen(false);
    };
    document.addEventListener("mousedown", onDocClick);
    window.addEventListener("keydown", onKey);
    return () => {
      document.removeEventListener("mousedown", onDocClick);
      window.removeEventListener("keydown", onKey);
    };
  }, [open]);

  return (
    <div ref={wrapRef} style={{ position: "relative", display: "inline-flex" }}>
      <span onClick={() => setOpen((v) => !v)}>{trigger}</span>
      {open ? (
        <div
          className="dropdown"
          role="menu"
          style={{
            position: "absolute",
            top: "calc(100% + 4px)",
            [align === "left" ? "left" : "right"]: 0,
            zIndex: "var(--hi-z-popup)",
          }}
        >
          {items.map((item, idx) => {
            if (item === "-") return <div key={idx} className="option-divider" />;
            return (
              <button
                key={item.key || item.label || idx}
                type="button"
                role="menuitem"
                disabled={item.disabled}
                title={item.disabledReason || item.label}
                className={`option ${item.danger ? "is-danger" : ""} ${item.disabled ? "is-disabled" : ""}`.trim()}
                onClick={() => {
                  if (item.disabled) return;
                  setOpen(false);
                  if (item.onClick) item.onClick();
                }}
              >
                {item.icon ? <Icon name={item.icon} size={15} /> : null}
                <span>{item.label}</span>
              </button>
            );
          })}
        </div>
      ) : null}
    </div>
  );
}
