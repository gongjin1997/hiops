// 状态显示（DESIGN.md 5.11）：表格和列表里用状态点（组件库 Badge），对象标题旁、确认框里用状态标签（组件库 Tag）。
// 文字一律要有；颜色和文案来自状态字典（lib/status），页面不写颜色。分类（没有好坏之分）直接用组件库 Tag。
import type { ReactNode } from "react";
import { Badge, Tag } from "antd";
import { CircleCheck, CircleX, Info, LoaderCircle, TriangleAlert } from "lucide-react";
import { statusOf, type StatusDomain, type Tone } from "@/lib/status";
import s from "./display.module.css";

const BADGE = { neutral: "default", success: "success", warning: "warning", error: "error", processing: "processing" } as const;
const TAG = { neutral: "default", success: "success", warning: "warning", error: "error", processing: "processing" } as const;
const TAG_TONE: Record<Tone, string> = {
  neutral: s.toneNeutral,
  success: s.toneSuccess,
  warning: s.toneWarning,
  error: s.toneError,
  processing: s.toneProcessing,
};
const ICON: Record<Tone, ReactNode> = {
  neutral: <Info size={12} aria-hidden />,
  success: <CircleCheck size={12} aria-hidden />,
  warning: <TriangleAlert size={12} aria-hidden />,
  error: <CircleX size={12} aria-hidden />,
  processing: <LoaderCircle size={12} aria-hidden className="hi-spin" />,
};

/** 状态点：表格单元格、列表项。 */
export function StatusDot({ tone, children }: { tone: Tone; children: ReactNode }) {
  return <Badge status={BADGE[tone]} text={children} />;
}

/** 按状态字典显示状态点：<Status domain="stack" value="running" /> */
export function Status({ domain, value }: { domain: StatusDomain; value: string | null | undefined }) {
  const st = statusOf(domain, value);
  return <StatusDot tone={st.tone}>{st.label}</StatusDot>;
}

/** 状态标签：对象标题旁、确认框、摘要栏。胶囊形、字重 600、浅底配深一档状态文字色（WCAG AA ≥ 4.5:1）。 */
export function StatusTag({ tone, children, icon = true }: { tone: Tone; children: ReactNode; icon?: boolean }) {
  return (
    <Tag
      color={TAG[tone]}
      variant="filled"
      className={[s.statusTag, !icon && s.statusTagPlain, TAG_TONE[tone]].filter(Boolean).join(" ")}
      icon={icon ? ICON[tone] : undefined}
    >
      {children}
    </Tag>
  );
}

/** 按状态字典显示状态标签。 */
export function StatusBadge({ domain, value }: { domain: StatusDomain; value: string | null | undefined }) {
  const st = statusOf(domain, value);
  return <StatusTag tone={st.tone}>{st.label}</StatusTag>;
}
