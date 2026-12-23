// 测试里读表格的列宽（组件库按列定义写在 colgroup 里）。没写宽度的列按 160 计，和 DESIGN.md 5.6 的算法一致。
export function colWidths(root: ParentNode): number[] {
  return Array.from(root.querySelectorAll('colgroup col')).map((c) =>
    parseInt(c.getAttribute('style')?.match(/width:\s*(\d+)px/)?.[1] ?? '160', 10),
  )
}

/** 720 宽抽屉里 inset 表格能用的宽度：正文左右各留 24，表格左右各伸出 12（DESIGN.md 5.6、5.14）。 */
export const DRAWER_TABLE_WIDTH = 720 - 24 * 2 + 12 * 2
