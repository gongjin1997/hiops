export type Op = { type: 'same' | 'add' | 'del'; text: string; a?: number; b?: number }

/** 逐行对比（最长公共子序列）。配置文件一般几百行，足够快 */
export function diffLines(before: string, after: string): Op[] {
  const a = before.split('\n')
  const b = after.split('\n')
  const n = a.length
  const m = b.length
  const dp: number[][] = Array.from({ length: n + 1 }, () => new Array<number>(m + 1).fill(0))
  for (let i = n - 1; i >= 0; i--)
    for (let j = m - 1; j >= 0; j--)
      dp[i]![j] = a[i] === b[j] ? dp[i + 1]![j + 1]! + 1 : Math.max(dp[i + 1]![j]!, dp[i]![j + 1]!)
  const ops: Op[] = []
  let i = 0
  let j = 0
  while (i < n && j < m) {
    if (a[i] === b[j]) ops.push({ type: 'same', text: a[i]!, a: ++i, b: ++j })
    else if (dp[i + 1]![j]! >= dp[i]![j + 1]!) ops.push({ type: 'del', text: a[i]!, a: ++i })
    else ops.push({ type: 'add', text: b[j]!, b: ++j })
  }
  while (i < n) ops.push({ type: 'del', text: a[i]!, a: ++i })
  while (j < m) ops.push({ type: 'add', text: b[j]!, b: ++j })
  return ops
}
