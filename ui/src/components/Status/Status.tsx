// 状态点、状态标签、分类标签（DESIGN.md 5.17）。文字一律必须有；颜色和文案来自状态字典（lib/status），页面不写颜色。
import type { ReactNode } from "react";
import { CircleCheck, CircleDot, CircleX, Info, LoaderCircle, TriangleAlert } from "lucide-react";
import { statusOf, type StatusDomain, type Tone } from "@/lib/status";
import s from "./status.module.css";

const DOT: Record<Tone, string> = { neutral: "", success: s.success, warning: s.warning, error: s.error, processing: s.processing };
const TAG: Record<Tone, string> = { neutral: s.tagNeutral, success: s.tagSuccess, warning: s.tagWarning, error: s.tagError, processing: s.tagProcessing };

export function StatusDot({ tone, children, small }: { tone: Tone; children: ReactNode; small?: boolean }) {
  return <span className={[s.dot, DOT[tone], small ? s.small : ""].join(" ")}>{children}</span>;
}

/** 按状态字典显示状态点：<Status domain="stack" value="running" /> */
export function Status({ domain, value, small }: { domain: StatusDomain; value: string | null | undefined; small?: boolean }) {
  const st = statusOf(domain, value);
  return <StatusDot tone={st.tone} small={small}>{st.label}</StatusDot>;
}

const ICON: Record<Tone, ReactNode> = {
  neutral: <CircleDot aria-hidden />,
  success: <CircleCheck aria-hidden />,
  warning: <TriangleAlert aria-hidden />,
  error: <CircleX aria-hidden />,
  processing: <LoaderCircle aria-hidden className={s.spin} />,
};

export function StatusTag({ tone, children, icon = true }: { tone: Tone; children: ReactNode; icon?: boolean }) {
  return (
    <span className={[s.tag, TAG[tone]].join(" ")}>
      {icon && (tone === "processing" ? ICON.processing : tone === "neutral" ? <Info aria-hidden /> : ICON[tone])}
      {children}
    </span>
  );
}

/** 按状态字典显示状态标签：对象面板、卡片标题旁、确认框。 */
export function StatusBadge({ domain, value }: { domain: StatusDomain; value: string | null | undefined }) {
  const st = statusOf(domain, value);
  return <StatusTag tone={st.tone}>{st.label}</StatusTag>;
}

/** 分类标签：没有好坏之分的分类（场景、类型、可见范围、执行通道）。 */
export function Tag({ children, outline, icon }: { children: ReactNode; outline?: boolean; icon?: ReactNode }) {
  return (
    <span className={[s.cat, outline ? s.catOutline : ""].join(" ")}>
      {icon}
      {children}
    </span>
  );
}
