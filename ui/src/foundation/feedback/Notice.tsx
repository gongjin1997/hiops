// 提示条（DESIGN.md 5.12）：组件库 Alert。放在步骤内容顶部、表单上方、表单操作行上方（服务端错误）、内容区顶部。
// 只有“知道了就不必再看”的提示可以关闭（记在本地偏好）；错误和警告不可关闭，问题解决后自动消失。
import { useState, type ReactNode } from "react";
import { Alert, Typography } from "antd";
import { CircleAlert, CircleCheck, Info, TriangleAlert } from "lucide-react";
import { msg } from "@/i18n";
import { readPref, writePref } from "@/lib/prefs";
import { SmallSize } from "../layout/SmallSize";
import { renderErrorText } from "./RequestError";

export type NoticeType = "info" | "success" | "warning" | "error";

const ICON: Record<NoticeType, ReactNode> = {
  info: <Info size={16} aria-hidden />,
  success: <CircleCheck size={16} aria-hidden />,
  warning: <TriangleAlert size={16} aria-hidden />,
  error: <CircleAlert size={16} aria-hidden />,
};

export interface NoticeProps {
  type?: NoticeType;
  /** 加粗的引导语，和正文在同一行 */
  title?: ReactNode;
  children?: ReactNode;
  /** 右侧的操作：链接按钮或按钮（自动是小号，5.1） */
  action?: ReactNode;
  /** 可关闭的提示（仅 info、success）：关闭后按这个键记住，不再显示 */
  dismissKey?: string;
}

export function Notice({ type = "info", title, children, action, dismissKey }: NoticeProps) {
  const [hidden, setHidden] = useState(() => (dismissKey ? readPref<boolean>(`notice.${dismissKey}`, false) : false));
  if (hidden) return null;
  const closable = !!dismissKey && (type === "info" || type === "success");
  const body = type === "error" ? renderErrorText(children) : children;
  return (
    <Alert
      type={type}
      showIcon
      icon={ICON[type]}
      role={type === "error" ? "alert" : "status"}
      title={
        title ? (
          <>
            <Typography.Text strong>{title}</Typography.Text>
            {body !== undefined && body !== null && body !== "" && " "}
            {body}
          </>
        ) : body
      }
      action={action && <SmallSize>{action}</SmallSize>}
      closable={closable ? { "aria-label": msg.common.close, onClose: () => { writePref(`notice.${dismissKey}`, true); setHidden(true); } } : false}
    />
  );
}
