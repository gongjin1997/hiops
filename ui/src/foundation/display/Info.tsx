// 信息展示（DESIGN.md 5.10）：描述列表、统计卡、辅助说明、阶段条、分段进度条。
// 描述列表是组件库 Descriptions 的统一配置（标签在上、空值“—”、按宽度 4/3/2/1 列）；统计卡是 Card 加 Statistic。
import { createContext, useContext, type KeyboardEvent, type ReactNode } from "react";
import { Link } from "react-router";
import { Card, Descriptions, Flex, Progress, Statistic, Typography, type DescriptionsProps } from "antd";
import { ChevronRight } from "lucide-react";
import { msg } from "@/i18n";
import { EMPTY } from "@/lib/format";
import type { Tone } from "@/lib/status";
import { usePhone } from "@/lib/compat/useMedia";
import { StatusDot } from "./Status";
import s from "./info.module.css";

const val = (v: ReactNode) => (v === null || v === undefined || v === "" ? EMPTY : v);

export interface DescItem {
  label: ReactNode;
  value: ReactNode;
  /** 跟在值后面的辅助说明（辅助色小字，隔 8），如“仅含本次返回的节点”；不要自己拼在值里 */
  hint?: ReactNode;
  /** 占几列：all 占满一行 */
  span?: 1 | 2 | "all";
  key?: string;
}

export interface DescriptionListProps {
  items: (DescItem | false | null | undefined)[];
  /** 固定列数；不写则按宽度 4/3/2/1 列。手机上（3.6）一律一列、标签在左，和列表卡片的“列名 值”一个读法 */
  columns?: number;
  /** vertical：标签在值上方（默认）；horizontal：标签在左（侧栏的对象概要） */
  layout?: "vertical" | "horizontal";
  /** 分节标题和右侧操作 */
  title?: ReactNode;
  extra?: ReactNode;
}

/** 手机上描述列表标签列的宽度：放得下 6 个字 */
const PHONE_LABEL_WIDTH = 104;

/** 描述列表：组件库 Descriptions，空值显示“—”。 */
export function DescriptionList({ items, columns, layout = "vertical", title, extra }: DescriptionListProps) {
  const phone = usePhone();
  const list = items.filter(Boolean) as DescItem[];
  const antItems: DescriptionsProps["items"] = list.map((it, i) => ({
    key: it.key ?? String(i),
    label: it.label,
    // 值的格子组件库按弹性布局排，值和说明之间的空格会被吃掉：说明由这里排成一组、隔 8
    children: it.hint ? <Flex wrap align="baseline" gap={8}><span>{val(it.value)}</span><Hint>{it.hint}</Hint></Flex> : val(it.value),
    span: it.span === "all" ? "filled" : it.span,
  }));
  return (
    <Descriptions
      className={phone || layout === "horizontal" ? s.descHorizontal : s.desc}
      items={antItems}
      layout={phone ? "horizontal" : layout}
      colon={false}
      size="small"
      title={title}
      extra={extra}
      styles={phone ? { label: { width: PHONE_LABEL_WIDTH } } : undefined}
      column={phone ? 1 : columns ?? (layout === "horizontal" ? 1 : { xs: 1, sm: 2, md: 2, lg: 3, xl: 4, xxl: 4 })}
    />
  );
}

/** 详情页侧栏顶部的对象摘要：名称（可换行）、一行状态和类型、几项关键属性（标签在左）。 */
export function ObjectSummary({ name, meta, facts }: { name: ReactNode; meta?: ReactNode; facts?: { label: ReactNode; value: ReactNode }[] }) {
  return (
    <Flex vertical gap={8} className={s.object}>
      <Typography.Title level={5} className={s.objectName}>{name}</Typography.Title>
      {meta && <Flex wrap align="center" gap={8}>{meta}</Flex>}
      {facts && facts.length > 0 && (
        <Descriptions
          className={s.objectFacts}
          items={facts.map((f, i) => ({ key: String(i), label: f.label, children: val(f.value) }))}
          column={1}
          colon={false}
          size="small"
        />
      )}
    </Flex>
  );
}

/** 辅助说明：12/20、辅助色（字段下的提示、列表项的第二行、单元格里的补充）。 */
export function Hint({ children }: { children: ReactNode }) {
  return <Typography.Text type="secondary" className={s.hint}>{children}</Typography.Text>;
}

/** 补充行里“变坏的方向”（错误色）与“变好的方向”（成功色）。 */
export function Trend({ bad, children }: { bad?: boolean; children: ReactNode }) {
  return <Typography.Text className={s.trend} type={bad ? "danger" : "success"}>{children}</Typography.Text>;
}

/** 整张卡是链接时看上去像按钮：空格和 Enter 一样能打开（不带修饰键、按住不重复）。 */
function spaceOpens(e: KeyboardEvent<HTMLAnchorElement>) {
  if (e.key !== " " || e.altKey || e.ctrlKey || e.metaKey || e.shiftKey) return;
  e.preventDefault();
  if (!e.repeat) e.currentTarget.click();
}

/** 统计行放在卡片里时，里面的统计项不画框 */
const BareStats = createContext(false);

/** 统计卡：整张卡是链接，跳到带筛选条件的列表（Enter 或空格打开）；或者是本页的筛选开关（onClick + pressed）。
 *  数字一律正文色，问题由补充行的文字和颜色来说。 */
export function StatTile({ label, value, unit, sub, to, spark, onClick, pressed }: {
  label: ReactNode; value: ReactNode; unit?: ReactNode; sub?: ReactNode; to?: string; spark?: ReactNode;
  onClick?: () => void; pressed?: boolean;
}) {
  const bare = useContext(BareStats) && !to && !onClick;
  const content = (
    <>
      <Statistic
        title={<span className={s.statHead}><span className={s.statName}>{label}</span>{to && <ChevronRight size={16} aria-hidden className={s.statGo} />}</span>}
        value={value as string | number}
        formatter={typeof value === "number" || typeof value === "string" ? undefined : () => value}
        suffix={value === msg.common.empty ? undefined : unit}
      />
      {sub && <div className={s.statSub} onMouseEnter={fullOnHover}>{sub}</div>}
      {spark}
    </>
  );
  if (bare) return <div className={s.statBare}>{content}</div>;
  const body = (
    <Card hoverable={!!to || !!onClick} className={[s.stat, pressed ? s.statOn : ""].join(" ")} styles={{ body: { padding: 16 } }}>
      {content}
    </Card>
  );
  if (to) return <Link to={to} className={s.statLink} onKeyDown={spaceOpens}>{body}</Link>;
  if (onClick) return <button type="button" className={s.statButton} aria-pressed={!!pressed} onClick={onClick}>{body}</button>;
  return body;
}

/** 被省略时悬停显示全文（内容可能是带颜色的片段，拿不到现成的字符串）。 */
function fullOnHover(e: { currentTarget: HTMLElement }) {
  const el = e.currentTarget;
  el.title = el.scrollWidth > el.clientWidth ? el.textContent ?? "" : "";
}

/** 一行统计卡：宽屏 4 列，窄屏 2 列。bare：放在卡片里用，只读的统计项不画框（5.10）；能点的仍是一张卡，看得出能点。 */
export function StatRow({ bare = false, children }: { bare?: boolean; children: ReactNode }) {
  return <BareStats.Provider value={bare}><div className={s.stats}>{children}</div></BareStats.Provider>;
}

/**
 * 阶段条：段数等于场景的一级阶段数（组件库 Progress 的分段样式）。已完成的段墨色，失败的段错误色，
 * 全部完成且成功时全部成功色，未到的段浅底。done：已完成的阶段数；failed：停在第 done 段失败；allOk：全部完成且成功。
 * 条后的文字是当前阶段的名称（stage）；没有名称时写“2/4”。状态另起一列，不写在这里，免得同一行出现两遍。
 * 条的总宽固定（段数不同时每段宽度不同），同一列里各行的文字从同一处开始。
 */
const STAGE_BAR = 64;
const STAGE_GAP = 2;

export function StageBar({ total, done, failed, allOk, stage }: { total: number; done: number; failed?: boolean; allOk?: boolean; stage?: string }) {
  const steps = Math.max(1, total);
  const colors = Array.from({ length: steps }, (_, i) => {
    if (allOk) return "var(--hi-color-success-icon)";
    if (i < done) return "var(--hi-color-primary)";
    if (i === done && failed) return "var(--hi-color-error)";
    return "var(--hi-color-fill-3)";
  });
  const current = Math.min(total, failed ? done + 1 : Math.max(1, done + (allOk ? 0 : 1)));
  const filled = allOk ? steps : Math.min(steps, done + (failed ? 1 : 0));
  return (
    <Flex align="center" gap={8} className={s.stage} role="img" aria-label={msg.common.stageOf(current, total, stage)}>
      <span className={s.stageBar}>
        <Progress steps={steps} percent={(filled / steps) * 100} strokeColor={colors} showInfo={false}
          size={[Math.max(4, Math.floor((STAGE_BAR - (steps - 1) * STAGE_GAP) / steps)), 4]} aria-hidden />
      </span>
      <span className={stage ? undefined : s.stageCount}>{stage ?? `${current}/${total}`}</span>
    </Flex>
  );
}

export interface SegmentPart {
  tone: Extract<Tone, "success" | "processing" | "warning" | "error" | "neutral">;
  label: string;
  count: number;
}

const SEG: Record<SegmentPart["tone"], string> = { success: s.segOk, processing: s.segRun, warning: s.segWarn, error: s.segErr, neutral: "" };

/** 分段进度条：一批服务或主机的执行情况；成功、进行中、失败几段，等待的留底槽色；下方是图例（组件库没有多段进度条）。 */
export function SegmentBar({ parts, total, legend = true }: { parts: SegmentPart[]; total?: number; legend?: boolean }) {
  const sum = total ?? parts.reduce((a, p) => a + p.count, 0);
  const summary = parts.map((p) => `${p.label} ${p.count}`).join(msg.common.listSep);
  return (
    <div className={s.segWrap}>
      <div className={s.seg} role="img" aria-label={summary}>
        {parts.filter((p) => p.tone !== "neutral" && p.count > 0).map((p) => (
          <i key={p.label} className={SEG[p.tone]} style={{ width: `${sum ? (p.count / sum) * 100 : 0}%` }} />
        ))}
      </div>
      {legend && (
        <Flex wrap gap="8px 20px" className={s.legend}>
          {parts.map((p) => (
            <StatusDot key={p.label} tone={p.tone}>
              {p.label}
              <b>{p.count}</b>
            </StatusDot>
          ))}
        </Flex>
      )}
    </div>
  );
}
