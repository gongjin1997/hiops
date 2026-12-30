import type { LogLine } from './LogViewer'

export const PAGE = 2000
const EXTRA = 6

// 只记录实测的额外高度。树状数组的下标为原始行号，翻本地页无须搬移数据。
export class RowHeights {
  // 未挂载前按 text-code 估计。量到实际行高后，占位和可见范围使用同一高度。
  constructor(readonly lineHeight = 20) {}

  private extra = new Map<number, number>()
  private sums = new Map<number, number>()

  measure(index: number, height: number) {
    const value = Math.max(0, height - this.lineHeight)
    const delta = value - (this.extra.get(index) ?? 0)
    if (!delta) return
    if (value) this.extra.set(index, value)
    else this.extra.delete(index)
    // 使用稀疏节点，追加时不必为新长度重建前缀和。
    for (let i = index + 1; i < 0x80000000; i += i & -i) {
      const sum = (this.sums.get(i) ?? 0) + delta
      if (sum) this.sums.set(i, sum)
      else this.sums.delete(i)
    }
  }

  top(index: number) {
    let y = index * this.lineHeight
    for (let i = index; i > 0; i -= i & -i) y += this.sums.get(i) ?? 0
    return y
  }

  // 查找跨过视口顶边的行，顶部加载区和末尾说明分别归到首末行。
  at(y: number, first: number, count: number) {
    let lo = first,
      hi = count
    while (lo + 1 < hi) {
      const mid = Math.floor((lo + hi) / 2)
      if (this.top(mid) <= y) lo = mid
      else hi = mid
    }
    return lo
  }

  range(first: number, count: number, row: number, height: number) {
    const capacity = Math.ceil(height / this.lineHeight) + 1
    const start = Math.max(first, Math.min(row, count - capacity))
    const from = Math.max(first, start - EXTRA)
    const to = Math.min(count, start + capacity + EXTRA)
    return {
      from,
      to,
      before: this.top(from) - this.top(first),
      after: this.top(count) - this.top(to),
    }
  }
}

// 调用方轮询时可能重建整批对象。没有行 ID，比较相同的连续区间，不能把每次增长都当成前插。
export function previousStart(prev: LogLine[], next: LogLine[]): number | undefined {
  const growth = next.length - prev.length
  if (!prev.length || growth < 0) return
  const same = (line: LogLine, other: LogLine) =>
    line === other ||
    (line.text === other.text && line.level === other.level && line.at === other.at)
  const matches = (start: number) => prev.every((line, i) => same(line, next[start + i]))
  if (!growth) return matches(0) ? 0 : undefined
  const preferEarlier = prev[0] !== next[0] && prev[0] === next[growth]
  if (preferEarlier && matches(growth)) return growth
  if (matches(0)) return 0
  if (!preferEarlier && matches(growth)) return growth
  if (growth < 2) return

  // 前插与追加同批到达。旧首行的对象仍在时，沿用原来的优先级。
  const index = next.indexOf(prev[0], 1)
  if (index > 0 && index < growth && matches(index)) return index

  // 首尾相同的分隔行可能对应多个候选。KMP 失配时复用已匹配的前缀，
  // 继续查找完整区间，不对每个候选从头扫描。两端已在上面检查过。
  const prefix = new Uint32Array(prev.length)
  function advance(length: number, line: LogLine) {
    while (!same(prev[length], line)) {
      if (length === 0) return 0
      length = prefix[length - 1]
    }
    return length + 1
  }
  for (let i = 1; i < prev.length; i++) prefix[i] = advance(prefix[i - 1], prev[i])
  let length = 0
  for (let i = 1; i < next.length - 1; i++) {
    length = advance(length, next[i])
    if (length === prev.length) return i + 1 - length
  }
}
