// 测试里按标签读取描述列表（kit 的 DescriptionList）的值：标签是 dt，值是同一组里的 dd。
export function descValue(label: string, root: ParentNode = document): string | null {
  return descCell(label, root)?.textContent ?? null
}

/** 标签对应的值所在的元素，用来在值里找复制按钮、时间等。 */
export function descCell(label: string, root: ParentNode = document): HTMLElement | null {
  const labels = [...root.querySelectorAll('dt')].filter((el) => el.textContent?.trim() === label)
  if (labels.length !== 1) throw new Error(`描述列表标签“${label}”出现 ${labels.length} 次`)
  return labels[0].parentElement?.querySelector<HTMLElement>('dd') ?? null
}
