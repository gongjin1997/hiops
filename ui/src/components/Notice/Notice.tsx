// 提示条（DESIGN.md 5.24）：步骤内容的顶部、表单上方、表单操作行的上方（服务端错误）、内容区顶部。
// 只有“知道了就不必再看”的提示可以关闭（记在本地偏好）；错误和警告不可关闭，问题解决后自动消失。
import { useState, type ReactNode } from "react";
import { CircleAlert, CircleCheck, Info, TriangleAlert, X } from "lucide-react";
import { msg } from "@/i18n";
import { readPref, writePref } from "@/lib/prefs";
import { renderErrorText } from "./RequestError";
import s from "./notice.module.css";

export type NoticeType = "info" | "success" | "warning" | "error";

const ICON: Record<NoticeType, ReactNode> = {
  info: <Info size={16} aria-hidden />,
  success: <CircleCheck size={16} aria-hidden />,
  warning: <TriangleAlert size={16} aria-hidden />,
  error: <CircleAlert size={16} aria-hidden />,
};

export function Notice({ type = "info", title, children, action, dismissKey }: { type?: NoticeType; title?: ReactNode; children?: ReactNode; action?: ReactNode; dismissKey?: string }) {
  const [hidden, setHidden] = useState(() => (dismissKey ? readPref<boolean>(`notice.${dismissKey}`, false) : false));
  if (hidden) return null;
  const closable = !!dismissKey && (type === "info" || type === "success");
  return (
    <div className={[s.notice, type !== "info" ? s[type] : ""].join(" ")} role={type === "error" ? "alert" : "status"}>
      <span className={s.icon}>{ICON[type]}</span>
      <div className={s.body}>
        {title && <span className={s.title}>{title}</span>}
        {type === "error" ? renderErrorText(children) : children}
        {action && <span className={s.action}>{action}</span>}
      </div>
      {closable && (
        <button type="button" className={s.close} aria-label={msg.common.close} onClick={() => { writePref(`notice.${dismissKey}`, true); setHidden(true); }}>
          <X size={14} aria-hidden />
        </button>
      )}
    </div>
  );
}
