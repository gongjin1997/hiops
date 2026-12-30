// 下载：全站共用一处，CSV 能直接用表格软件打开，内容不会被当成公式。
import { afterEach, describe, expect, it, vi } from 'vitest'
import { captureDownloads } from '@/testing/download'
import { csvOf, saveCsv, saveFile } from '../download'

afterEach(() => {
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

it('下载两份文件后分别回收对应地址', () => {
  vi.useFakeTimers()
  const saved = captureDownloads()
  saveFile('abc', 'a.txt', 'text/plain')
  saveCsv('b.csv', ['名称'], [['x']])
  expect(saved.map((f) => f.name)).toEqual(['a.txt', 'b.csv'])
  expect(saved[0].blob.size).toBe(3)
  expect(URL.revokeObjectURL).not.toHaveBeenCalled()
  vi.advanceTimersByTime(500)
  expect(vi.mocked(URL.revokeObjectURL).mock.calls).toEqual(saved.map((f) => [f.url]))
})
