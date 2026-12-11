// 蜂窝图（DESIGN.md 5.36）：一格一台主机（或一个执行目标），按分组排成蜂窝；和表格是同一份数据的两种视图。
import { Fragment, useLayoutEffect, useMemo, useRef, useState, type KeyboardEvent, type MouseEvent, type ReactNode } from "react";
import { msg } from "@/i18n";
import { cssVar } from "@/design/tokens";
import { StatusDot } from "@/components/Status/Status";
import type { Tone } from "@/lib/status";
import s from "./hex.module.css";

export type HexMode = "node" | "run" | "check" | "version";
type Kind = "ok" | "run" | "warn" | "err" | "idle" | "skip" | "c1" | "c2" | "c3";

/** 各模式的状态（图例按这个顺序排）：[状态键, 画法, 状态点的类别] */
const MODES: Record<HexMode, [string, Kind, Tone][]> = {
  node: [["ok", "ok", "success"], ["warn", "warn", "warning"], ["err", "err", "error"], ["idle", "idle", "neutral"]],
  run: [["ok", "ok", "success"], ["run", "run", "processing"], ["err", "err", "error"], ["wait", "idle", "neutral"], ["skip", "skip", "neutral"]],
  check: [["ok", "ok", "success"], ["warn", "warn", "warning"], ["err", "err", "error"], ["idle", "idle", "neutral"]],
  version: [["v1", "c1", "neutral"], ["v2", "c2", "neutral"], ["v3", "c3", "neutral"], ["idle", "idle", "neutral"]],
};
const FILL: Record<Kind, string> = {
  ok: cssVar("hex-ok"), run: cssVar("hex-run"), warn: cssVar("hex-warn"), err: cssVar("hex-err"), idle: cssVar("hex-idle"), skip: cssVar("hex-idle"),
  c1: cssVar("chart-1"), c2: cssVar("chart-2"), c3: cssVar("chart-3"),
};
const BAD = new Set<Kind>(["err", "warn"]);
const SQ3 = Math.sqrt(3);

export interface HexItem {
  id: string;
  /** 该模式下的状态键 */
  state: string;
  name: string;
  ip?: string;
  /** 一句原因：“2 分钟内没有心跳，最后一次 14:29:51” */
  why?: string;
  /** 版本分布模式：具体版本号 */
  version?: string;
}

export interface HexGroup {
  key: string;
  name: string;
  items: HexItem[];
}

/** 格宽按台数取档（同一张图里格子一样大）。 */
export function hexSizeFor(count: number): number {
  if (count <= 200) return 28;
  if (count <= 1000) return 16;
  return 10;
}

function hexPath(cx: number, cy: number, r: number, rc: number): string {
  const v = Array.from({ length: 6 }, (_, k) => {
    const a = (Math.PI / 180) * (-90 + 60 * k);
    return [cx + r * Math.cos(a), cy + r * Math.sin(a)] as const;
  });
  const t = Math.min(0.45, rc / r);
  const lerp = (p: readonly number[], q: readonly number[], f: number) => [p[0]! + (q[0]! - p[0]!) * f, p[1]! + (q[1]! - p[1]!) * f];
  let d = "";
  for (let k = 0; k < 6; k += 1) {
    const p = v[k]!;
    const a = lerp(p, v[(k + 5) % 6]!, t);
    const b = lerp(p, v[(k + 1) % 6]!, t);
    d += `${k ? "L" : "M"}${a[0]!.toFixed(2)} ${a[1]!.toFixed(2)}Q${p[0].toFixed(2)} ${p[1].toFixed(2)} ${b[0]!.toFixed(2)} ${b[1]!.toFixed(2)}`;
  }
  return `${d}Z`;
}

function Glyph({ kind, cx, cy, w }: { kind: Kind; cx: number; cy: number; w: number }) {
  if (w < 16) return null;
  const g = w * 0.26;
  if (kind === "err") return <rect x={cx - g / 2} y={cy - g / 2} width={g} height={g} rx={1} fill={cssVar("color-bg-container")} pointerEvents="none" />;
  if (kind === "warn")
    return <rect x={cx - g / 2} y={cy - g / 2} width={g} height={g} rx={1} fill={cssVar("color-text")} transform={`rotate(45 ${cx} ${cy})`} pointerEvents="none" />;
  if (kind === "run") {
    const rr = w * 0.17;
    const sw = Math.max(1.5, w * 0.07);
    const c = 2 * Math.PI * rr;
    return (
      <circle className={s.ring} cx={cx} cy={cy} r={rr} fill="none" stroke={cssVar("color-bg-container")} strokeWidth={sw}
        strokeDasharray={`${c * 0.72} ${c * 0.28}`} strokeLinecap="round" pointerEvents="none" />
    );
  }
  return null;
}

function Cell({ kind, cx, cy, r, w, dim }: { kind: Kind; cx: number; cy: number; r: number; w: number; dim: boolean }) {
  const rc = Math.max(1, w * 0.08);
  const hollow = kind === "idle" || kind === "skip";
  return (
    <>
      <path
        className={[s.cell, dim ? s.dim : ""].join(" ")}
        d={hexPath(cx, cy, hollow ? r - 0.75 : r, rc)}
        fill={FILL[kind]}
        stroke={hollow ? cssVar("hex-idle-border") : undefined}
        strokeWidth={hollow ? 1.5 : undefined}
        strokeDasharray={kind === "skip" ? "2.5 2" : undefined}
      />
      {!dim && <Glyph kind={kind} cx={cx} cy={cy} w={w} />}
    </>
  );
}

export function hexStates(mode: HexMode) {
  return MODES[mode];
}

/** 图例：每个状态一个开关，带格子样例、名称和台数。关掉的状态在图里变淡（28%），不消失。 */
export function HexLegend({ mode, counts, hidden, onToggle, labels }: { mode: HexMode; counts: Record<string, number>; hidden: string[]; onToggle: (state: string) => void; labels: Record<string, string> }) {
  return (
    <div className={s.legend} role="group" aria-label={msg.common.legend}>
      {MODES[mode].map(([key, kind]) => {
        const off = hidden.includes(key);
        return (
          <button key={key} type="button" className={[s.li, off ? s.off : ""].join(" ")} aria-pressed={!off} onClick={() => onToggle(key)}>
            <svg width={14} height={16} viewBox="0 0 14 16" aria-hidden>
              <Cell kind={kind} cx={7} cy={8} r={7} w={12} dim={false} />
            </svg>
            {labels[key] ?? key}
            <b>{counts[key] ?? 0}</b>
          </button>
        );
      })}
    </div>
  );
}

export interface HexGridProps {
  mode: HexMode;
  groups: HexGroup[];
  /** 状态键 → 显示名（由页面按业务给出，如“失联”“未接入”） */
  labels: Record<string, string>;
  hidden?: string[];
  onlyBad?: boolean;
  badFirst?: boolean;
  size?: number;
  selected?: Set<string>;
  onSelect?: (ids: Set<string>) => void;
  onOpen?: (item: HexItem) => void;
  /** 计量单位：“台”“个” */
  unit?: string;
  /** 悬停卡片的最后一行：能做什么 */
  hint?: string;
  /** 分组的异常数怎么叫：“失联”“失败” */
  badLabel?: string;
  warnLabel?: string;
  /** 两列排布（组都比较小时） */
  twoColumns?: boolean;
  ariaLabel: string;
}

export function HexGrid(props: HexGridProps) {
  const { mode, groups, labels, hidden = [], onlyBad, badFirst, selected, onSelect, onOpen, unit = msg.common.unitHost, hint, badLabel, warnLabel, twoColumns, ariaLabel } = props;
  const wrapRef = useRef<HTMLDivElement>(null);
  const [width, setWidth] = useState(800);
  useLayoutEffect(() => {
    const el = wrapRef.current;
    if (!el) return;
    setWidth(el.clientWidth);
    if (typeof ResizeObserver === "undefined") return;
    const ro = new ResizeObserver(() => setWidth(el.clientWidth));
    ro.observe(el);
    return () => ro.disconnect();
  }, []);

  const total = groups.reduce((a, g) => a + g.items.length, 0);
  const w = props.size ?? hexSizeFor(total);
  const gap = w <= 10 ? 1 : 2;
  const R = w / SQ3;
  const r = R - gap / SQ3;
  const pitchY = 1.5 * R;
  const kinds = useMemo(() => Object.fromEntries(MODES[mode].map(([k, kind, tone]) => [k, { kind, tone }])) as Record<string, { kind: Kind; tone: Tone }>, [mode]);
  const kindOf = (st: string): Kind => kinds[st]?.kind ?? "idle";
  const colWidth = twoColumns ? (width - 40) / 2 : width;
  const cols = Math.max(1, Math.floor((colWidth - w / 2) / w));

  // 排列：默认按主机名；“异常优先”把每组里异常的格子排到组首
  const laid = groups.map((g) => {
    const items = badFirst ? [...g.items].sort((a, b) => Number(BAD.has(kindOf(b.state))) - Number(BAD.has(kindOf(a.state)))) : g.items;
    return { ...g, items };
  });
  const flat = laid.flatMap((g, gi) => g.items.map((it, i) => ({ it, gi, i })));
  const grid = total <= 500;
  const [focus, setFocus] = useState(0);
  const [hover, setHover] = useState<{ gi: number; i: number; x: number; y: number } | null>(null);

  const posOf = (i: number) => {
    const row = Math.floor(i / cols);
    const col = i % cols;
    return { cx: w / 2 + col * w + (row % 2 ? w / 2 : 0), cy: R + row * pitchY, row, col };
  };

  const toggleSel = (id: string) => {
    if (!onSelect) return;
    const next = new Set(selected ?? []);
    if (next.has(id)) next.delete(id);
    else next.add(id);
    onSelect(next);
  };

  const onCellClick = (e: MouseEvent, it: HexItem) => {
    if (e.shiftKey) toggleSel(it.id);
    else onOpen?.(it);
  };

  const onKeyDown = (e: KeyboardEvent) => {
    if (!grid || !flat.length) return;
    const cur = flat[focus];
    if (!cur) return;
    const g = laid[cur.gi]!;
    const p = posOf(cur.i);
    let next = focus;
    const globalIndex = (gi: number, i: number) => flat.findIndex((f) => f.gi === gi && f.i === i);
    if (e.key === "ArrowRight") next = Math.min(flat.length - 1, focus + 1);
    else if (e.key === "ArrowLeft") next = Math.max(0, focus - 1);
    else if (e.key === "ArrowDown" || e.key === "ArrowUp") {
      const row = p.row + (e.key === "ArrowDown" ? 1 : -1);
      const target = row * cols + p.col;
      if (target >= 0 && target < g.items.length) next = globalIndex(cur.gi, target);
      else if (e.key === "ArrowDown" && cur.gi < laid.length - 1) next = globalIndex(cur.gi + 1, 0);
      else if (e.key === "ArrowUp" && cur.gi > 0) next = globalIndex(cur.gi - 1, 0);
    } else if (e.key === "PageDown" && cur.gi < laid.length - 1) next = globalIndex(cur.gi + 1, 0);
    else if (e.key === "PageUp" && cur.gi > 0) next = globalIndex(cur.gi - 1, 0);
    else if (e.key === " ") {
      e.preventDefault();
      toggleSel(cur.it.id);
      return;
    } else if (e.key === "Enter") {
      onOpen?.(cur.it);
      return;
    } else return;
    e.preventDefault();
    setFocus(Math.max(0, next));
  };

  const focused = flat[focus];
  return (
    <div
      ref={wrapRef}
      className={[s.wrap, twoColumns ? s.cols2 : ""].join(" ")}
      role={grid ? "grid" : undefined}
      aria-label={ariaLabel}
      tabIndex={grid && flat.length ? 0 : undefined}
      onKeyDown={onKeyDown}
      aria-activedescendant={grid && focused ? `hex-${focused.it.id}` : undefined}
    >
      {laid.map((g, gi) => {
        const rows = Math.ceil(g.items.length / cols) || 1;
        const h = 2 * R + (rows - 1) * pitchY;
        const svgW = Math.min(colWidth, cols * w + (rows > 1 ? w / 2 : 0));
        const bad = g.items.filter((it) => kindOf(it.state) === "err").length;
        const warn = g.items.filter((it) => kindOf(it.state) === "warn").length;
        const summary = msg.common.hexGroupSummary(g.name, g.items.length, unit, bad + warn);
        return (
          <div key={g.key} role={grid ? "rowgroup" : "img"} aria-label={grid ? g.name : `${summary}${msg.common.hexUseTable}`}>
            <div className={s.groupHead}>
              <b>{g.name}</b>
              <span>{g.items.length} {unit}</span>
              {(bad > 0 || warn > 0) && <span>·</span>}
              {bad > 0 && <span className={s.bad}>{badLabel ?? labels.err} {bad}</span>}
              {warn > 0 && <span className={s.warnText}>{warnLabel ?? labels.warn} {warn}</span>}
            </div>
            <svg className={s.svg} width={svgW} height={h} aria-hidden={!grid}>
              {g.items.map((it, i) => {
                const { cx, cy } = posOf(i);
                const kind = kindOf(it.state);
                const dim = hidden.includes(it.state) || (!!onlyBad && !BAD.has(kind));
                const isSel = selected?.has(it.id);
                const isFocus = grid && focused?.it.id === it.id && document.activeElement === wrapRef.current;
                return (
                  <g
                    key={it.id}
                    id={`hex-${it.id}`}
                    role={grid ? "gridcell" : undefined}
                    aria-label={grid ? msg.common.hexCellLabel(it.name, labels[it.state] ?? it.state, g.name) : undefined}
                    aria-selected={grid ? !!isSel : undefined}
                    onMouseEnter={() => setHover({ gi, i, x: cx, y: cy })}
                    onMouseLeave={() => setHover(null)}
                    onClick={(e) => onCellClick(e, it)}
                  >
                    <Cell kind={kind} cx={cx} cy={cy} r={r} w={w} dim={dim} />
                    {isSel && <path d={hexPath(cx, cy, r + 2.5, Math.max(1, w * 0.1))} fill="none" stroke={cssVar("color-primary")} strokeWidth={2} pointerEvents="none" />}
                    {hover && hover.gi === gi && hover.i === i && (
                      <path d={hexPath(cx, cy, r + 2, Math.max(1, w * 0.1))} fill="none" stroke={cssVar("color-text-secondary")} strokeWidth={1.5} pointerEvents="none" />
                    )}
                    {isFocus && <path d={hexPath(cx, cy, r + 3, Math.max(1, w * 0.1))} fill="none" stroke={cssVar("color-accent")} strokeWidth={2} pointerEvents="none" />}
                  </g>
                );
              })}
            </svg>
          </div>
        );
      })}
      {hover && (() => {
        const g = laid[hover.gi];
        const it = g?.items[hover.i];
        if (!g || !it) return null;
        const svgs = wrapRef.current?.querySelectorAll("svg");
        const svgEl = svgs?.[hover.gi];
        const host = wrapRef.current?.getBoundingClientRect();
        const box = svgEl?.getBoundingClientRect();
        if (!host || !box) return null;
        const x = box.left - host.left + hover.x;
        const y = box.top - host.top + hover.y;
        const right = x + w + 248 < host.width;
        const st = kinds[it.state];
        return (
          <div className={s.tip} style={{ left: right ? x + w * 0.8 : x - w * 0.8 - 248, top: Math.max(0, y - 20) }}>
            <div className={s.tipHead}>
              {it.name}
              {it.ip && <span className={s.tipIp}>{it.ip}</span>}
            </div>
            <div className={s.tipRow}>
              <StatusDot tone={st?.tone ?? "neutral"}>{mode === "version" && it.version ? it.version : labels[it.state] ?? it.state}</StatusDot>
            </div>
            {it.why && <div className={s.tipWhy}>{it.why}</div>}
            <div className={s.tipMeta}>{g.name}</div>
            {hint && <div className={s.tipKey}>{hint}</div>}
          </div>
        );
      })()}
    </div>
  );
}

/** 卡片脚：总数和各异常状态的台数。 */
export function hexFootSummary(mode: HexMode, groups: HexGroup[], labels: Record<string, string>, unit: string): ReactNode {
  const counts: Record<string, number> = {};
  let total = 0;
  for (const g of groups) for (const it of g.items) { counts[it.state] = (counts[it.state] ?? 0) + 1; total += 1; }
  const parts = MODES[mode].filter(([k, kind]) => kind !== "ok" && kind !== "c1" && (counts[k] ?? 0) > 0).map(([k]) => `${labels[k] ?? k} ${counts[k]}`);
  return (
    <Fragment>
      {msg.common.totalOf(String(total), unit)}
      {parts.length ? `${msg.common.colon}${parts.join(msg.common.listSep)}` : ""}
    </Fragment>
  );
}
