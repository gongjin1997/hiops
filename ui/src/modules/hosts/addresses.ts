/** 机器访问平台用的地址。浏览器里就是能用的地址时用它；用 127.0.0.1 打开平台时，机器连不过来，换成服务器自己的 */
export function serverAddresses(origin: string, own: string[]): string[] {
  const local = /\/\/(localhost|127\.|\[::1\])/.test(origin)
  return [...new Set(local ? [...own, origin] : [origin, ...own])]
}

/** 一行一个地址，也认 10.0.0.11-15 这种一段 */
export function parseAddresses(text: string): string[] {
  const out: string[] = []
  for (const word of text.split(/[\s,，;；、]+/).filter(Boolean)) {
    const m = /^(\d+\.\d+\.\d+\.)(\d+)-(\d+)(:\d+)?$/.exec(word)
    if (!m || Number(m[3]) < Number(m[2]) || Number(m[3]) > 255) {
      out.push(word)
      continue
    }
    for (let i = Number(m[2]); i <= Number(m[3]); i++) out.push(`${m[1]}${i}${m[4] ?? ''}`)
  }
  return [...new Set(out)]
}
