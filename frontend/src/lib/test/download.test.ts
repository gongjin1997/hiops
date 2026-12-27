// 下载：全站共用一处，CSV 能直接用表格软件打开，内容不会被当成公式。
import { afterEach, describe, expect, it, vi } from 'vitest'
import { csvOf, saveCsv, saveFile } from '../download'

afterEach(() => {
  vi.restoreAllMocks()
  vi.useRealTimers()
})

describe('csvOf', () => {
  it('带 BOM，逗号、引号、换行加引号', () => {
    const csv = csvOf([
      ['主机名', '说明'],
      ['app-01', 'hello, "world"'],
      ['app-02', '两\n行'],
    ])
    expect(csv.startsWith('\uFEFF主机名,说明\r\n')).toBe(true)
    expect(csv).toContain('"hello, ""world"""')
    expect(csv).toContain('"两\n行"')
  })

  it('公式开头的文字前面加单引号，数字和空值不动', () => {
    const csv = csvOf([['=CMD()', ' +SUM(A1)', '＝1', '\t1', '@x', -3, null, undefined]])
    expect(csv).toBe("\uFEFF'=CMD(),' +SUM(A1),'＝1,'\t1,'@x,-3,,\r\n")
  })
})

it('点一次链接就回收地址，文件名和内容对得上', async () => {
  vi.useFakeTimers()
  const create = vi.fn((_: Blob) => 'blob:1')
  const revoke = vi.fn()
  vi.stubGlobal('URL', Object.assign(URL, { createObjectURL: create, revokeObjectURL: revoke }))
  const names: string[] = []
  vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(function (
    this: HTMLAnchorElement,
  ) {
    names.push(this.download)
  })
  saveFile('abc', 'a.txt', 'text/plain')
  saveCsv('b.csv', ['名称'], [['x']])
  expect(names).toEqual(['a.txt', 'b.csv'])
  expect(create.mock.calls[0][0].size).toBe(3)
  expect(revoke).not.toHaveBeenCalled()
  vi.advanceTimersByTime(500)
  expect(revoke).toHaveBeenCalledTimes(2)
})
