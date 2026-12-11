// 提示条与四种页面/区块状态（加载、空、错误、无权限，DESIGN.md 5.24, 5.26, 5.27）。
import React from "react";
import { Icon, Button } from "./Button";
import { Link } from "../lib/router";
import { commonCopy } from "../i18n/zh-CN";

export function Alert({ tone = "info", title, action, className = "", children }) {
  const iconMap = { info: "info", success: "check-circle", warning: "warn", error: "x-circle" };
  return (
    <div className={`alert ${tone} ${className}`.trim()} role={tone === "error" || tone === "warning" ? "alert" : "status"}>
      <Icon name={iconMap[tone] || "info"} size={16} />
      <div style={{ flex: 1, minWidth: 0 }}>
        {title ? <div className="title">{title}</div> : null}
        {children ? <div>{children}</div> : null}
      </div>
      {action ? <div>{action}</div> : null}
    </div>
  );
}

export function LoadingSkeleton({ rows = 5 }) {
  return (
    <div className="card-pad" role="status" aria-label={commonCopy.loading}>
      <div className="col" style={{ gap: 12 }}>
        {Array.from({ length: rows }, (_, i) => (
          <div key={i} className="skeleton" style={{ width: `${92 - (i % 3) * 14}%` }} />
        ))}
      </div>
    </div>
  );
}

export function EmptyState({ icon = "inbox", title = commonCopy.empty, desc, action, page = false }) {
  return (
    <div className={`empty ${page ? "page" : ""}`.trim()}>
      <Icon name={icon} size={page ? 56 : 40} strokeWidth={1.2} />
      <div className="t">{title}</div>
      {desc ? <p className="hint" style={{ maxWidth: 480 }}>{desc}</p> : null}
      {action ? <div style={{ marginTop: 8 }}>{action}</div> : null}
    </div>
  );
}

export function ErrorState({ error, title = commonCopy.loadError, onRetry, page = false }) {
  const msg = typeof error === "string" ? error : error?.message || "服务暂时不可用";
  if (error?.status === 403) {
    return <ForbiddenState desc={msg} page={page} />;
  }
  return (
    <EmptyState
      icon="x-circle"
      title={title}
      desc={msg}
      page={page}
      action={onRetry ? <Button onClick={onRetry}>{commonCopy.retry}</Button> : null}
    />
  );
}

export function ForbiddenState({ title = commonCopy.forbiddenTitle, desc = commonCopy.forbiddenDesc, homeTo, page = false }) {
  return (
    <EmptyState
      icon="lock"
      title={title}
      desc={desc}
      page={page}
      action={homeTo ? <Link to={homeTo} className="btn">{commonCopy.backHome}</Link> : null}
    />
  );
}

export function PageState({ loading, error, empty, emptyTitle, emptyDesc, emptyAction, onRetry, children }) {
  if (loading) return <LoadingSkeleton />;
  if (error) return <ErrorState error={error} onRetry={onRetry} />;
  if (empty) return <EmptyState title={emptyTitle} desc={emptyDesc} action={emptyAction} />;
  return children;
}
