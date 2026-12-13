// 表格列按卡片宽度排布（DESIGN.md 5.8 列宽，2026-12-12 改）：16:9 屏幕上（内容区 ≥ 1024，即 1280 宽及以上的视口）
// 表格不出现横向滚动条。放不下时先把有固定宽度的列压到 80%（标了 keepWidth 的时间列不压），还放不下再从右往左收起次要列；
// 名称列（第一列）、操作列和标了 priority: 1 的列始终保留。实在放不下（窄于 1280 的窗口）才在卡片里横向滚动。

/** 操作列的键：不压缩、不收起、不省略。 */
export const ACTION_KEYS = new Set(["ops", "op", "action", "actions", "act"]);

/** 没写宽度的列（自适应列）最少要的宽度；名称列不小于 200（5.8）。 */
export const FLEX_MIN = 160;
export const NAME_MIN = 200;
/** 固定宽度的列最多压到原宽度的 80%，再窄就收起列。 */
export const SHRINK = 0.8;
const FLOOR = 56;
/** 操作列是末列，外侧内边距 24（比普通列多 12，再留 12 给“更多”的箭头）；页面写的宽度按内容估，这里补上。 */
export const ACTION_PAD = 24;
/** 首列外侧内边距 24，比普通列多 12：首列写了固定宽度（例如时间在第一列）时补上，免得内容被截断。 */
export const FIRST_PAD = 12;

export interface FitInput {
  key: string;
  width?: number | string;
  /** 1：始终显示；3：放不下时最先收起；不写时是 2 */
  priority?: 1 | 2 | 3;
  /** 不压缩（时间列）：放不下时照原宽度，宁可收起别的列 */
  keepWidth?: boolean;
}

export interface FitResult {
  /** 显示哪些列（按原顺序） */
  visible: string[];
  /** 每列的宽度；不在表里的列不设宽度，分剩余空间 */
  widths: Record<string, number>;
  /** 收起了哪些列 */
  hidden: string[];
  /** 需要横向滚动时的表格宽度 */
  scrollX?: number;
}

interface Item {
  key: string;
  index: number;
  width: number;
  flex: boolean;
  /** 不压缩 */
  rigid: boolean;
  keep: boolean;
  rank: number;
}

/**
 * avail：卡片内可用宽度；extra：选择列、展开列这些不在 columns 里的固定宽度。
 * avail 为 0（还没量到宽度）时原样返回。
 */
export function fitColumns(columns: FitInput[], avail: number, extra = 0): FitResult {
  const items: Item[] = columns.map((c, index) => {
    const flex = typeof c.width !== "number";
    return {
      key: c.key,
      index,
      width: flex ? (index === 0 ? NAME_MIN : FLEX_MIN) : (c.width as number) + (ACTION_KEYS.has(c.key) ? ACTION_PAD : index === 0 ? FIRST_PAD : 0),
      flex,
      rigid: !flex && c.keepWidth === true,
      keep: index === 0 || ACTION_KEYS.has(c.key) || c.priority === 1,
      rank: c.priority === 3 ? 2 : 1,
    };
  });
  const all = items.map((x) => x.key);
  if (avail <= 0) return { visible: all, widths: {}, hidden: [] };

  const min = (x: Item) => (x.flex || x.rigid || ACTION_KEYS.has(x.key) ? x.width : Math.max(FLOOR, Math.round(x.width * SHRINK)));
  const sum = (list: Item[], f: (x: Item) => number) => list.reduce((acc, x) => acc + f(x), 0);
  const room = avail - extra;

  let visible = items;
  const order = items.filter((x) => !x.keep).sort((a, b) => b.rank - a.rank || b.index - a.index);
  const hidden: string[] = [];
  while (sum(visible, min) > room && order.length > 0) {
    const drop = order.shift() as Item;
    hidden.push(drop.key);
    visible = visible.filter((x) => x !== drop);
  }

  const widths: Record<string, number> = {};
  const minSum = sum(visible, min);
  if (minSum > room) {
    for (const x of visible) widths[x.key] = min(x);
    return { visible: visible.map((x) => x.key), widths, hidden, scrollX: minSum + extra };
  }
  const full = sum(visible, (x) => x.width);
  if (full <= room) {
    // 放得下：固定宽度的列照原宽度，自适应列分剩余空间
    for (const x of visible) if (!x.flex) widths[x.key] = x.width;
    return { visible: visible.map((x) => x.key), widths, hidden };
  }
  // 放不下原宽度：在最小宽度和原宽度之间按同一比例压缩
  const t = (room - minSum) / (full - minSum);
  for (const x of visible) {
    const lo = min(x);
    widths[x.key] = Math.floor(lo + (x.width - lo) * t);
  }
  return { visible: visible.map((x) => x.key), widths, hidden };
}
