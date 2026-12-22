// 设计令牌（DESIGN.md 第 4 节）：唯一来源。运行时写成 :root 上的 --hi-* 变量（自写组件用），
// 同时生成 Ant Design 的主题（theme.ts）。取值与设计稿 docs/design/mockups/tokens.css 一致，由 tokens.test.ts 核对。
export const tokens = {
  "font-family": "\"Inter\", \"Noto Sans SC\", \"Source Han Sans SC\", \"Noto Sans CJK SC\", -apple-system, BlinkMacSystemFont, \"Segoe UI\", \"PingFang SC\", \"Hiragino Sans GB\", \"Microsoft YaHei\", sans-serif",
  "font-family-code": "\"JetBrains Mono\", ui-monospace, SFMono-Regular, Menlo, Consolas, \"Noto Sans SC\", \"Source Han Sans SC\", \"Noto Sans CJK SC\", \"PingFang SC\", \"Microsoft YaHei\", monospace",
  "color-primary": "#1f1e1c",
  "color-primary-hover": "#363532",
  "color-primary-active": "#141413",
  "color-primary-bg": "#ebe9e4",
  "color-primary-border": "#afaca1",
  "color-accent": "#c6613f",
  "color-accent-hover": "#b85734",
  "color-accent-bg": "#fbf0ea",
  "color-accent-border": "#f1c6b4",
  "color-brand": "#d97757",
  "color-brand-light": "#eda488",
  "color-brand-dark": "#b4532f",
  "color-text": "#1f1e1c",
  "color-text-secondary": "#51504a",
  "color-text-tertiary": "#6b6961",
  "color-text-disabled": "#b5b3aa",
  "color-text-inverse": "#faf9f5",
  "color-link": "#1f1e1c",
  "color-link-underline": "#afaca1",
  "color-bg-layout": "#f5f4ef",
  "color-bg-container": "#ffffff",
  "color-bg-spotlight": "#262624",
  "color-fill-1": "#faf9f6",
  "color-fill-2": "#f0eee9",
  "color-fill-3": "#e6e4dc",
  "color-fill-selected": "#ebe9e4",
  "color-nav-hover": "#ebeae3",
  "color-border": "#e6e4db",
  "color-border-strong": "#d3d0c6",
  "color-border-hover": "#afaca1",
  "color-split": "#eeede8",
  "color-mask": "rgb(20 20 19 / 40%)",
  "color-neutral-icon": "#8e8c84",
  "color-highlight": "#f6dca6",
  "color-success": "#296e38",
  "color-success-icon": "#37914b",
  "color-success-bg": "#ebf8ec",
  "color-success-border": "#b9debd",
  "color-info": "#255d96",
  "color-info-icon": "#3377be",
  "color-info-bg": "#edf5fd",
  "color-info-border": "#bed5f0",
  "color-warning": "#875806",
  "color-warning-icon": "#ba8900",
  "color-warning-bg": "#fef4e0",
  "color-warning-border": "#f0d19e",
  "color-error": "#b3222b",
  "color-error-hover": "#9a1d25",
  "color-error-bg": "#ffefec",
  "color-error-border": "#f8c4c0",
  "color-success-on-dark": "#78bf7b",
  "color-info-on-dark": "#79b0e8",
  "color-warning-on-dark": "#d5a13c",
  "color-error-on-dark": "#f7857d",
  "hex-ok": "#b9debd",
  "hex-run": "#3377be",
  "hex-warn": "#ba8900",
  "hex-err": "#b3222b",
  "hex-idle": "#ffffff",
  "hex-idle-border": "#8e8c84",
  "chart-1": "#4068aa",
  "chart-2": "#cd6e4c",
  "chart-3": "#2baea1",
  "chart-4": "#7761b0",
  "chart-5": "#59863d",
  "chart-6": "#bb6690",
  "chart-7": "#d0a643",
  "chart-8": "#b23f43",
  "chart-1-tint": "#bbcbe9",
  "chart-1-hover": "rgba(64, 104, 170, 0.1)",
  "chart-grid": "#eeede8",
  "chart-axis": "#d3d0c6",
  "code-keyword": "#6953a0",
  "code-string": "#497032",
  "code-number": "#9a4729",
  "code-function": "#3c62a1",
  "code-type": "#17726d",
  "code-comment": "#6b6961",
  "term-black": "#1f1e1c",
  "term-red": "#b3222b",
  "term-green": "#296e38",
  "term-yellow": "#875806",
  "term-blue": "#255d96",
  "term-magenta": "#8a3d7a",
  "term-cyan": "#17726d",
  "term-white": "#51504a",
  "term-bright-black": "#6b6961",
  "term-bright-red": "#cc343a",
  "term-bright-green": "#2c7d3e",
  "term-bright-yellow": "#8f6500",
  "term-bright-blue": "#2d6cb0",
  "term-bright-magenta": "#a5488f",
  "term-bright-cyan": "#1a7c77",
  "term-bright-white": "#1f1e1c",
  "font-size-sm": "12px",
  "line-height-sm": "20px",
  "font-size-label": "13px",
  "line-height-label": "20px",
  "font-size": "14px",
  "line-height": "22px",
  "font-size-lg": "16px",
  "line-height-lg": "24px",
  "font-size-xl": "20px",
  "line-height-xl": "28px",
  "font-size-stat": "28px",
  "line-height-stat": "36px",
  "space-2": "2px",
  "space-4": "4px",
  "space-8": "8px",
  "space-12": "12px",
  "space-16": "16px",
  "space-20": "20px",
  "space-24": "24px",
  "space-32": "32px",
  "space-48": "48px",
  "radius-xs": "4px",
  "radius-sm": "6px",
  "radius": "8px",
  "radius-lg": "12px",
  "radius-xl": "16px",
  "radius-full": "999px",
  "shadow-raised": "0 1px 2px rgb(20 20 19 / 8%)",
  "shadow-popup": "0 12px 28px -6px rgb(20 20 19 / 14%), 0 2px 6px rgb(20 20 19 / 6%)",
  "shadow-modal": "0 24px 56px -12px rgb(20 20 19 / 26%), 0 4px 12px rgb(20 20 19 / 6%)",
  "shadow-focus": "0 0 0 3px rgb(198 97 63 / 20%)",
  "shadow-focus-error": "0 0 0 3px rgb(179 34 43 / 16%)",
  "size-header": "48px",
  "size-sidebar": "220px",
  "size-sidebar-collapsed": "56px",
  "size-control": "32px",
  "size-control-sm": "24px",
  "size-control-lg": "40px",
  "size-row": "44px",
  "size-row-compact": "36px",
  "z-sticky": "10",
  "z-sidebar": "90",
  "z-header": "100",
  "z-overlay": "1000",
  "z-popup": "1050",
  "z-message": "1100",
  "z-tooltip": "1200",
  "motion-fast": "100ms",
  "motion-base": "200ms",
  "motion-ease": "cubic-bezier(0.2, 0, 0, 1)",
} as const;

export type TokenName = keyof typeof tokens;

/** 引用令牌的 CSS 变量，例如 cssVar("color-text") → "var(--hi-color-text)"。 */
export const cssVar = (name: TokenName): string => `var(--hi-${name})`;

/** :root 上的全部令牌变量。 */
export const tokensCssText = (): string =>
  `:root{${Object.entries(tokens).map(([k, v]) => `--hi-${k}:${v}`).join(";")}}`;

/** 把令牌写成 :root 变量。在渲染前调用一次（main.tsx）。 */
export function installTokens(doc: Document = document): void {
  const id = "hi-tokens";
  let el = doc.getElementById(id) as HTMLStyleElement | null;
  if (!el) {
    el = doc.createElement("style");
    el.id = id;
    doc.head.prepend(el);
  }
  el.textContent = tokensCssText();
}

const FONT_PRELOAD_CJK = String.fromCodePoint(0x8fd0, 0x7ef4, 0x5e73, 0x53f0);

/**
 * 应用启动时预热 Inter 与思源黑体 Regular（DESIGN.md 4.2）：
 * - Inter 配合构建期注入的 <link rel="preload">，避免登录页暂无拉丁字母时浏览器报预加载未使用；
 * - 思源黑体 Regular 走 @font-face 的 local() 优先顺序，本机已装思源黑体 / Noto Sans CJK SC 时零下载，
 *   未装时在登录页即开始拉取常用字子集，不预拉 Bold 子集。
 */
export function preloadSiteFonts(doc: Document = document): void {
  const fonts = doc.fonts;
  if (!fonts || typeof fonts.load !== "function") return;
  void fonts.load('400 14px "Inter"', "HiOPS 0123456789").catch(() => undefined);
  void fonts.load('400 14px "Noto Sans SC"', doc.title || FONT_PRELOAD_CJK).catch(() => undefined);
}
