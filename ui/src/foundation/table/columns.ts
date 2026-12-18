// 列定义与列设置（DESIGN.md 5.6）：首列（对象名称）和操作列固定显示、固定位置；其余列可以隐藏、拖动排序。
// 列放不下时整表横向滚动，首列和操作列钉在两侧，不再悄悄收起列。
import type { ReactNode } from "react";
import type { ColumnType } from "antd/es/table/interface";
import type { TablePrefs } from "./prefs";

export interface Column<T> extends Omit<ColumnType<T>, "sorter" | "sortOrder" | "key" | "title" | "hidden"> {
  key: string;
  title: ReactNode;
  /** 列设置里显示的列名；title 不是纯文字时要写 */
  label?: string;
  /** 服务端支持排序的字段名；不写则不能排序 */
  sortKey?: string;
  /** 能否在列设置里隐藏。首列和操作列始终显示，写了也不生效 */
  hideable?: boolean;
  /** 默认隐藏的次要列：用户可以在列设置里打开 */
  defaultHidden?: boolean;
}

/** 操作列的 key：始终显示、钉在最右、不省略。只认这两个：数据列常叫 action、op（审计动作、发布类型），不能被当成操作列钉住、隐藏不了。 */
export const ACTION_KEYS = new Set(["ops", "actions"]);

/** 时间列宽：放得下完整的 YYYY-MM-DD HH:mm:ss（14px 等宽数字约 157）加两侧内边距 24。 */
export const TIME_WIDTH = 188;

/** 没写宽度的列按这个宽度计入横向滚动的总宽。 */
export const FALLBACK_WIDTH = 160;

export const isActionColumn = (c: { key: string }) => ACTION_KEYS.has(c.key);

export const columnLabel = (c: { key: string; title: ReactNode; label?: string }) =>
  c.label ?? (typeof c.title === "string" || typeof c.title === "number" ? String(c.title) : c.key);

export interface ResolvedColumns<T> {
  /** 全部列，按用户顺序；首列在最前、操作列在最后 */
  ordered: Column<T>[];
  /** 当前显示的列 */
  visible: Column<T>[];
  /** 能在列设置里调整的列 */
  adjustable: (key: string) => boolean;
  isVisible: (key: string) => boolean;
}

export function resolveColumns<T>(columns: Column<T>[], prefs: TablePrefs): ResolvedColumns<T> {
  const first = columns[0];
  const pinned = new Set<string>();
  if (first && !isActionColumn(first)) pinned.add(first.key);
  for (const c of columns) if (isActionColumn(c)) pinned.add(c.key);
  const adjustable = (key: string) => !pinned.has(key) && columns.find((c) => c.key === key)?.hideable !== false;

  // 中间列按用户顺序排；代码里新加的列插在它前一列之后
  const middle = columns.filter((c) => !pinned.has(c.key));
  const byKey = new Map(middle.map((c) => [c.key, c]));
  const order = (prefs.order ?? []).filter((k) => byKey.has(k));
  for (let i = 0; i < middle.length; i++) {
    const key = middle[i].key;
    if (order.includes(key)) continue;
    const prev = middle.slice(0, i).reverse().find((c) => order.includes(c.key));
    order.splice(prev ? order.indexOf(prev.key) + 1 : 0, 0, key);
  }
  const head = first && pinned.has(first.key) && !isActionColumn(first) ? [first] : [];
  const tail = columns.filter((c) => isActionColumn(c));
  const ordered = [...head, ...order.map((k) => byKey.get(k) as Column<T>), ...tail];

  const isVisible = (key: string) => {
    if (!adjustable(key)) return true;
    const override = prefs.columns?.[key];
    if (override !== undefined) return override;
    return !columns.find((c) => c.key === key)?.defaultHidden;
  };
  return { ordered, visible: ordered.filter((c) => isVisible(c.key)), adjustable, isVisible };
}

/** 横向滚动的总宽：各列宽度之和（没写宽度的按 FALLBACK_WIDTH）加勾选列、展开列。 */
export function totalWidth(columns: { width?: number | string }[], extra: number): number {
  return columns.reduce((sum, c) => sum + (typeof c.width === "number" ? c.width : FALLBACK_WIDTH), extra);
}
