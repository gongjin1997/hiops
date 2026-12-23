// 测试里按标签读取描述列表（组件库 Descriptions）的值：横排时标签和值在同一格，竖排时值在下一行的同一列。
export function descValue(label: string, root: ParentNode = document): string | null {
  return descCell(label, root)?.textContent ?? null;
}

/** 标签对应的值所在的元素，用来在值里找复制按钮、时间等。 */
export function descCell(label: string, root: ParentNode = document): HTMLElement | null {
  const labels = [...root.querySelectorAll(".ant-descriptions-item-label")].filter(el => el.textContent?.trim() === label);
  if (labels.length !== 1) throw new Error(`描述列表标签“${label}”出现 ${labels.length} 次`);
  const el = labels[0];
  const same = el.parentElement?.querySelector<HTMLElement>(".ant-descriptions-item-content");
  if (same) return same;
  const cell = el.closest("th, td") as HTMLTableCellElement | null;
  const row = cell?.parentElement as HTMLTableRowElement | null;
  const next = row?.nextElementSibling as HTMLTableRowElement | null;
  if (!cell || !row || !next) return null;
  let column = 0;
  for (const c of Array.from(row.cells)) {
    if (c === cell) break;
    column += c.colSpan;
  }
  let at = 0;
  for (const c of Array.from(next.cells)) {
    if (at === column) return c.querySelector<HTMLElement>(".ant-descriptions-item-content") ?? c;
    at += c.colSpan;
  }
  return null;
}
