// 对象面板、描述列表、键值条、统计卡、分区导航、列表行、时间线（DESIGN.md 5.11、5.16、5.35）。
import type { ReactNode } from "react";
import { Link } from "react-router";
import { Tooltip } from "antd";
import { ChevronRight } from "lucide-react";
import { EMPTY } from "@/lib/format";
import type { Tone } from "@/lib/status";
import s from "./info.module.css";

const val = (v: ReactNode) => (v === null || v === undefined || v === "" ? EMPTY : v);

/** 键值条：分阶段流程里“当前生效的配置”。一行四格，最多 4 项；单行省略，悬停显示全文。 */
export function KeyValueStrip({ items }: { items: { label: ReactNode; value: ReactNode; title?: string }[] }) {
  return (
    <dl className={s.kv}>
      {items.slice(0, 4).map((it, i) => (
        <Tooltip key={i} title={it.title} mouseEnterDelay={0.4}>
          <div className={s.kvItem}>
            <dt>{it.label}</dt>
            <dd>{val(it.value)}</dd>
          </div>
        </Tooltip>
      ))}
    </dl>
  );
}

export interface DescItem {
  label: ReactNode;
  value: ReactNode;
  span?: 1 | 2 | "all";
}

/** 描述列表：宽度 ≥ 1200 时 4 列，992–1199 时 3 列，再窄 2 列，手机 1 列；空值“—”。 */
export function Descriptions({ items, columns }: { items: (DescItem | false | null | undefined)[]; columns?: number }) {
  return (
    <dl className={s.desc} style={columns ? { gridTemplateColumns: `repeat(${columns}, minmax(0, 1fr))` } : undefined}>
      {(items.filter(Boolean) as DescItem[]).map((it, i) => (
        <div key={i} className={[s.descItem, it.span === 2 ? s.span2 : it.span === "all" ? s.spanAll : ""].join(" ")}>
          <dt>{it.label}</dt>
          <dd>{val(it.value)}</dd>
        </div>
      ))}
    </dl>
  );
}

/** 统计卡：整张卡是链接，跳到带筛选条件的列表。数字一律正文色，问题由补充行的文字和颜色来说。 */
export function StatTile({ label, value, unit, sub, to, spark }: { label: ReactNode; value: ReactNode; unit?: ReactNode; sub?: ReactNode; to?: string; spark?: ReactNode }) {
  const inner = (
    <>
      <div className={s.statK}>
        {label}
        {to && <ChevronRight size={16} aria-hidden className={s.statGo} />}
      </div>
      <div className={s.statV}>
        {value}
        {unit && <small>{unit}</small>}
      </div>
      <div className={s.statS}>{sub}</div>
      {spark}
    </>
  );
  return to ? <Link className={s.stat} to={to}>{inner}</Link> : <div className={s.stat}>{inner}</div>;
}

export function StatRow({ children }: { children: ReactNode }) {
  return <div className={s.stats}>{children}</div>;
}

/** 补充行里“变坏的方向”（错误色 600）与“变好的方向”（成功色 600）。 */
export const Trend = ({ bad, children }: { bad?: boolean; children: ReactNode }) => <span className={bad ? s.bad : s.good}>{children}</span>;

/** 对象面板：分栏卡片左栏的顶部，取代原来的页面标题区。 */
export function ObjectPanel({ name, meta, facts }: { name: ReactNode; meta?: ReactNode; facts?: { label: ReactNode; value: ReactNode }[] }) {
  return (
    <div className={s.obj}>
      <div className={s.objName}>{name}</div>
      {meta && <div className={s.objMeta}>{meta}</div>}
      {facts && facts.length > 0 && (
        <dl className={s.objFacts}>
          {facts.map((f, i) => (
            <div key={i} style={{ display: "contents" }}>
              <dt>{f.label}</dt>
              <dd>{val(f.value)}</dd>
            </div>
          ))}
        </dl>
      )}
    </div>
  );
}

export interface SectionNavItem {
  key: string;
  label: ReactNode;
  to: string;
  count?: number;
  /** 分区的状态（如集成配置的“未配置 / 已配置并测试通过”）：右侧一个状态点，文字给读屏和悬停提示。 */
  status?: { tone: Tone; label: string };
}

const SUBNAV_TONE: Partial<Record<Tone, string>> = { success: s.subnavSuccess, warning: s.subnavWarning, error: s.subnavError, processing: s.subnavProcessing };

/** 分区导航：分区超过 6 个或需要分组时用左栏的竖排导航（12 号稿）。选中项带 aria-current。 */
export function SectionNav({ groups, active, label }: { groups: { title?: ReactNode; items: SectionNavItem[] }[]; active: string; label: string }) {
  return (
    <nav className={s.subnav} aria-label={label}>
      {groups.map((g, gi) => (
        <div key={gi}>
          {g.title && <div className={s.subnavGroup}>{g.title}</div>}
          {g.items.map((it) => (
            <Link key={it.key} to={it.to} className={[s.subnavItem, it.key === active ? s.subnavOn : ""].join(" ")} aria-current={it.key === active ? "page" : undefined}>
              {it.label}
              {it.count !== undefined && <span className={s.subnavCount}>{it.count}</span>}
              {it.status && (
                <span className={[s.subnavStatus, SUBNAV_TONE[it.status.tone] ?? ""].join(" ")} title={it.status.label}>
                  <span className="hi-visually-hidden">{it.status.label}</span>
                </span>
              )}
            </Link>
          ))}
        </div>
      ))}
    </nav>
  );
}

const LEAD: Partial<Record<Tone, string>> = { warning: s.leadWarning, error: s.leadError, processing: s.leadProcessing, success: s.leadSuccess };

/** 列表行：数量少、每条要读一句话的事项（待我处理、通知）。整行不可点，点的是尾部按钮和主体里的链接。 */
export function ListRow({ icon, tone, title, meta, trail }: { icon: ReactNode; tone?: Tone; title: ReactNode; meta?: ReactNode; trail?: ReactNode }) {
  return (
    <div className={s.listRow}>
      <div className={[s.lead, tone ? LEAD[tone] ?? "" : ""].join(" ")}>{icon}</div>
      <div className={s.listBody}>
        <div className={s.listTitle}>{title}</div>
        {meta && <div className={s.listMeta}>{meta}</div>}
      </div>
      {trail && <div className={s.trail}>{trail}</div>}
    </div>
  );
}

export interface TimelineItem {
  key: string;
  what: ReactNode;
  when: ReactNode;
  tone?: "neutral" | "success" | "error" | "current";
}

/** 时间线：按先后发生的事件。默认最新在上。 */
export function Timeline({ items }: { items: TimelineItem[] }) {
  const dot = { neutral: "", success: s.dotSuccess, error: s.dotError, current: s.dotInk };
  return (
    <ol className={s.timeline}>
      {items.map((it) => (
        <li key={it.key} className={s.tl}>
          <span className={[s.dot, dot[it.tone ?? "neutral"]].join(" ")} aria-hidden />
          <div>
            <div className={s.tlWhat}>{it.what}</div>
            <div className={s.tlWhen}>{it.when}</div>
          </div>
        </li>
      ))}
    </ol>
  );
}
