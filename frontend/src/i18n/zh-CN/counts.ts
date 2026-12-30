/** 一行里的几个分项数字：只写不是零的，中间用“ · ”隔开；全是零时返回空串，由调用处写“没有…”。 */
export const countParts = (...parts: [label: string, count: number][]) =>
  parts
    .filter(([, count]) => count > 0)
    .map(([label, count]) => `${label} ${count}`)
    .join(' · ')
