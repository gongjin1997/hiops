// 数据显示格式（DESIGN.md 4.5）：时间、时长、字节、路径、等宽文本、可复制的 ID、人。全部用组件库 Typography 渲染。
import type { ReactNode } from "react";
import { Tooltip, Typography } from "antd";
import { msg } from "@/i18n";
import { formatBytes, formatDuration, formatRelative, formatTime, timeHint, middleEllipsis, EMPTY } from "@/lib/format";
import { useDisplayTimezone } from "@/lib/format/site";
import s from "./display.module.css";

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
    <Typography.Text className={s.path}>
      {parts.map((p, i) => (
        <span key={i}>
          {p}
          {i < parts.length - 1 && <wbr />}
        </span>
      ))}
    </Typography.Text>
  );
}

/** 等宽文本：IP、路径、命令。secondary 时用辅助色。 */
export function Mono({ children, secondary }: { children: ReactNode; secondary?: boolean }) {
  return <Typography.Text className={s.mono} type={secondary ? "secondary" : undefined}>{children ?? EMPTY}</Typography.Text>;
}

/** ID、哈希：等宽，过长时中间省略，悬停看全文，旁边是组件库的复制按钮。 */
export function CopyText({ value, head = 12, tail = 4, mono = true, display }: { value: string | null | undefined; head?: number; tail?: number; mono?: boolean; display?: ReactNode }) {
  if (!value) return <span>{EMPTY}</span>;
  const shown = display ?? middleEllipsis(value, head, tail);
  const text = (
    <Typography.Text className={mono ? s.mono : undefined} copyable={{ text: value, tooltips: [msg.common.copy, msg.common.copied] }}>
      {shown}
    </Typography.Text>
  );
  return value !== shown ? <Tooltip title={value}>{text}</Tooltip> : text;
}

/** 人：姓名；需要区分时姓名后跟登录名（辅助色等宽）。 */
export function Person({ name, username }: { name?: string | null; username?: string | null }) {
  const n = (name ?? "").trim();
  const u = (username ?? "").trim();
  if (!n && !u) return <span>{EMPTY}</span>;
  return (
    <span className={s.person}>
      {n || u}
      {n && u && n !== u && <Typography.Text type="secondary" className={s.login}>{u}</Typography.Text>}
    </span>
  );
}
