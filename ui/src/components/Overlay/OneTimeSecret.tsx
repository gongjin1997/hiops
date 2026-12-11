// 一次性凭证（DESIGN.md 5.32）：主机接入凭证、节点密钥、临时密码、配置读取密钥只在签发的那一次显示。
// 不写进地址、localStorage、日志和错误上报；切换环境或离开页面时随组件卸载清除。
import { useEffect, useState, type ReactNode } from "react";
import { App } from "antd";
import { Copy, Download } from "lucide-react";
import { msg } from "@/i18n";
import { IconButton } from "@/components/IconButton/IconButton";
import { Notice } from "@/components/Notice/Notice";
import s from "./overlay.module.css";

export function OneTimeSecret({ secret, warning, expiresAt, filename, command }: {
  secret: string;
  /** 只显示一次、多久内有效、丢了怎么办 */
  warning: ReactNode;
  /** 到期时间（毫秒）；到期后文本框清空并显示“已过期” */
  expiresAt?: number;
  /** 下载时的文件名；不给则不提供下载 */
  filename?: string;
  /** 在目标机执行的命令（用文件路径引用凭证） */
  command?: ReactNode;
}) {
  const { message } = App.useApp();
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    if (!expiresAt) return;
    const t = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(t);
  }, [expiresAt]);
  const left = expiresAt ? Math.max(0, Math.floor((expiresAt - now) / 1000)) : null;
  const expired = left === 0;
  const mmss = left === null ? "" : `${String(Math.floor(left / 60)).padStart(2, "0")}:${String(left % 60).padStart(2, "0")}`;

  const copy = async () => {
    try {
      await navigator.clipboard.writeText(secret);
      void message.success(msg.common.copied);
    } catch {
      void message.error(msg.common.errors.operationFailed(0));
    }
  };
  const download = () => {
    const url = URL.createObjectURL(new Blob([secret], { type: "text/plain" }));
    const a = document.createElement("a");
    a.href = url;
    a.download = filename ?? "secret.txt";
    a.click();
    URL.revokeObjectURL(url);
  };

  return (
    <div>
      <Notice type="warning">{warning}</Notice>
      <div className={s.secretBox}>
        <span className={[s.secretText, expired ? s.secretExpired : ""].join(" ")} aria-label={msg.common.oneTimeSecret}>
          {expired ? msg.common.expired : secret}
        </span>
        {left !== null && <span className={s.countdown} aria-live="off">{expired ? "" : mmss}</span>}
        {!expired && <IconButton size="sm" label={msg.common.copy} icon={<Copy size={14} aria-hidden />} onClick={() => void copy()} />}
        {!expired && filename && <IconButton size="sm" label={msg.common.download} icon={<Download size={14} aria-hidden />} onClick={download} />}
      </div>
      {command && !expired && <div className={s.cmd}>{command}</div>}
    </div>
  );
}
