// 按 4.7 的格式显示数据：时间、相对时间、ID 与哈希（中间省略、可复制）、时长、字节、人。
import { useState, type ReactNode } from "react";
import { App, Tooltip } from "antd";
import { Check, Copy } from "lucide-react";
import { msg } from "@/i18n";
import { formatBytes, formatDuration, formatRelative, formatTime, timeHint, middleEllipsis, EMPTY } from "@/lib/format";
import { useDisplayTimezone } from "@/lib/format/site";
import s from "./display.module.css";
import { copyText } from "@/lib/compat/clipboard";

type TimeInput = string | number | Date | null | undefined;

/** 时间：完整时间用等宽数字；relative 时显示相对时间，悬停看完整时间。 */
export function Time({ value, relative }: { value: TimeInput; relative?: boolean }) {
  const zone = useDisplayTimezone();
  const full = formatTime(value, zone);
  if (full === EMPTY) return <span>{EMPTY}</span>;
  const hint = timeHint(value, zone, relative);
  const time = <time className={s.num} dateTime={full}>{relative ? formatRelative(value, new Date(), zone) : full}</time>;
  return hint ? <Tooltip title={hint}>{time}</Tooltip> : time;
}

export function Duration({ seconds }: { seconds: number | null | undefined }) {
  return <span className={s.num}>{formatDuration(seconds)}</span>;
}

export function Bytes({ value }: { value: number | null | undefined }) {
  return <span className={s.num}>{formatBytes(value)}</span>;
}

/** 路径、地址模板：等宽，放不下时优先在“/”“:”后换行，显示全文（表格里不截断路径）。 */
export function PathText({ value }: { value: string | null | undefined }) {
  if (!value) return <span>{EMPTY}</span>;
  const parts = value.split(/(?<=[/:])/);
  return (
    <span className={s.path}>
      {parts.map((p, i) => (
        <span key={i}>
          {p}
          {i < parts.length - 1 && <wbr />}
        </span>
      ))}
    </span>
  );
}

/** 等宽文本：IP、路径、命令。 */
export function Mono({ children }: { children: ReactNode }) {
  return <span className={s.mono}>{children ?? EMPTY}</span>;
}

/** ID、哈希：等宽，过长时中间省略，悬停看全文，旁边带复制按钮。 */
export function CopyText({ value, head = 12, tail = 4, mono = true, display }: { value: string | null | undefined; head?: number; tail?: number; mono?: boolean; display?: ReactNode }) {
  const { message } = App.useApp();
  const [done, setDone] = useState(false);
  if (!value) return <span>{EMPTY}</span>;
  const shown = display ?? middleEllipsis(value, head, tail);
  const copy = async () => {
    if (await copyText(value)) {
      setDone(true);
      window.setTimeout(() => setDone(false), 1500);
    } else {
      void message.error(msg.common.errors.operationFailed(0));
    }
  };
  return (
    <span className={s.copy}>
      <Tooltip title={value !== shown ? value : undefined}>
        <span className={[s.copyText, mono ? s.mono : ""].join(" ")}>{shown}</span>
      </Tooltip>
      <button type="button" className={s.copyBtn} aria-label={msg.common.copy} title={done ? msg.common.copied : msg.common.copy} onClick={() => void copy()}>
        {done ? <Check size={14} aria-hidden /> : <Copy size={14} aria-hidden />}
      </button>
    </span>
  );
}

/** 人：姓名；需要区分时姓名后跟登录名（辅助色等宽）。 */
export function Person({ name, username }: { name?: string | null; username?: string | null }) {
  const n = (name ?? "").trim();
  const u = (username ?? "").trim();
  if (!n && !u) return <span>{EMPTY}</span>;
  return (
    <span className={s.person}>
      {n || u}
      {n && u && n !== u && <span className={s.personLogin}>{u}</span>}
    </span>
  );
}
