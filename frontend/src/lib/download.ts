// 把内容存成本机文件。全站只有这一处，页面不自己拼下载链接。

/** 地址晚一点再回收：有的浏览器点完链接才开始读内容。 */
export function saveFile(content: Blob | string | ArrayBuffer, name: string, type = '') {
  const blob = content instanceof Blob ? content : new Blob([content], { type })
  const url = URL.createObjectURL(blob)
  try {
    const link = document.createElement('a')
    link.href = url
    link.download = name
    link.click()
  } finally {
    window.setTimeout(() => URL.revokeObjectURL(url), 500)
  }
}

/** 直接下载服务端的文件地址；文件名由服务端给 */
export function saveUrl(href: string) {
  const link = document.createElement('a')
  link.href = href
  link.download = ''
  link.click()
}

type Cell = string | number | null | undefined

/** 以 = + - @（含全角）开头的内容会被表格软件当成公式，前面加单引号；带逗号、引号和换行的加引号。 */
function quote(cell: Cell): string {
  const raw = String(cell ?? '')
  const text =
    typeof cell === 'string' && /^\t|^[\s\u200B-\u200F]*[=+\-@＝＋－＠]/u.test(raw)
      ? `'${raw}`
      : raw
  return /[",\r\n]/.test(text) ? `"${text.replace(/"/g, '""')}"` : text
}

/** 带 BOM 的 CSV，Excel 打开不乱码。要能改完再导回来的数据用服务端的 xlsx 导出（domain/Sheet），不用它。 */
export const csvOf = (rows: Cell[][]) =>
  '\uFEFF' + rows.map((r) => r.map(quote).join(',')).join('\r\n') + '\r\n'

export const saveCsv = (name: string, head: string[], rows: Cell[][]) =>
  saveFile(csvOf([head, ...rows]), name, 'text/csv;charset=utf-8')
