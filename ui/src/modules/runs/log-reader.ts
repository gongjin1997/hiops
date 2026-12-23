/** 页面上最多留这么多行，再多浏览器就卡了；全部的可以下载 */
export const mostLines = 5000

export interface LogText {
  lines: string[]
  /** 前面丢掉了多少行 */
  first: number
}

/** 一段一段地收日志，拆成行。没写完的最后一行每次重新看，进度条就在这一行上变 */
export function createLogReader(limit = mostLines): (part: string) => LogText {
  let done: string[] = []
  let rest = ''
  let first = 0
  return (part) => {
    const lines = (rest + part).split('\n')
    rest = lines.pop() ?? ''
    if (lines.length) {
      done = done.concat(lines)
      const extra = done.length - limit
      if (extra > 0) {
        done = done.slice(extra)
        first += extra
      }
    }
    return { lines: rest ? [...done, rest] : done, first }
  }
}
