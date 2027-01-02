// 导入对话框（DESIGN.md「导入与导出」）：先核对再写入；有错整份不写；核对后数据变了重新核对。
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { msg } from '@/i18n'
import { toast } from '@/kit'
import { ApiError } from '@/lib/request/errors'
import { api } from '@/lib/request/client'
import * as files from '@/lib/download'
import { ImportDialog } from '../ImportDialog'
import { maxSheetBytes, type ImportResult } from '../sheet'

const T = msg.sheet
const base: ImportResult = {
  applied: false,
  previewId: 'p1',
  created: 1,
  updated: 1,
  unchanged: 1,
  failed: 0,
  rows: [
    { row: 2, name: 'app-01', action: 'create' },
    {
      row: 3,
      name: 'app-02',
      action: 'update',
      changes: [{ column: '区域', from: '华东', to: '' }],
    },
    { row: 4, name: 'app-03', action: 'same' },
  ],
}
const bad: ImportResult = {
  ...base,
  previewId: '',
  created: 0,
  updated: 0,
  unchanged: 0,
  failed: 1,
  ignoredColumns: ['备注2'],
  rows: [
    {
      row: 2,
      name: 'x',
      action: 'error',
      problems: [{ column: 'IP 地址', message: '不是有效的地址' }],
    },
  ],
}
const file = () => new File(['a'], 'hosts.csv', { type: 'text/csv' })
let post: ReturnType<typeof vi.fn>
const close = vi.fn()
const done = vi.fn()

function mount() {
  render(
    <QueryClientProvider client={new QueryClient()}>
      <ImportDialog
        env="main"
        source={{ path: '/hosts', label: '主机资产' }}
        onClose={close}
        onDone={done}
      />
    </QueryClientProvider>,
  )
}
const pick = (f = file()) =>
  fireEvent.change(document.querySelector('input[type=file]')!, { target: { files: [f] } })
const sent = (n: number) => post.mock.calls[n][1] as FormData

beforeEach(() => {
  post = vi.fn()
  vi.spyOn(api, 'post').mockImplementation(post as typeof api.post)
})
afterEach(() => {
  cleanup()
  vi.clearAllMocks()
})

describe('ImportDialog', () => {
  it('核对后能按类别看，确认时带上核对编号写入', async () => {
    post.mockResolvedValueOnce(base).mockResolvedValueOnce({ ...base, applied: true })
    mount()
    pick()
    await screen.findByText('app-01')
    expect(post.mock.calls[0][0]).toBe('/environments/main/hosts/import')
    expect(sent(0).get('previewId')).toBeNull()
    expect(screen.getByText('区域：华东 → 空')).toBeTruthy()

    fireEvent.click(
      screen.getByRole('button', { name: new RegExp(`^${msg.status.importRow.update}`) }),
    )
    expect(screen.queryByText('app-01')).toBeNull()
    expect(screen.getByText('app-02')).toBeTruthy()

    fireEvent.click(screen.getByRole('button', { name: T.submit(2) }))
    await waitFor(() => expect(done).toHaveBeenCalledTimes(1))
    expect(sent(1).get('previewId')).toBe('p1')
    expect(close).toHaveBeenCalledTimes(1)
  })

  it('有一行不对就不能导入，默认只看出错的，能下载问题清单', async () => {
    const save = vi.spyOn(files, 'saveCsv').mockImplementation(() => {})
    post.mockResolvedValueOnce(bad)
    mount()
    pick()
    await screen.findByText('IP 地址：不是有效的地址')
    expect(screen.getByText(T.blocked(1))).toBeTruthy()
    expect(screen.getByText(T.ignored(['备注2']))).toBeTruthy()
    expect(screen.queryByRole('button', { name: /^导入 \d/ })).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: T.problems }))
    expect(save.mock.calls[0][2]).toEqual([[2, 'x', 'IP 地址', '不是有效的地址']])
  })

  it('核对之后数据变了：重新核对并说明，不照旧写', async () => {
    post
      .mockResolvedValueOnce(base)
      .mockRejectedValueOnce(new ApiError(409, '数据有变化'))
      .mockResolvedValueOnce({ ...base, previewId: 'p2' })
    mount()
    pick()
    fireEvent.click(await screen.findByRole('button', { name: T.submit(2) }))
    await screen.findByText(T.stale)
    expect(done).not.toHaveBeenCalled()
    expect(sent(2).get('previewId')).toBeNull()
  })

  it('超过大小上限的文件不上传，当场说明', () => {
    const warn = vi.spyOn(toast, 'warning')
    const big = file()
    Object.defineProperty(big, 'size', { value: maxSheetBytes + 1 })
    mount()
    pick(big)
    expect(warn).toHaveBeenCalledWith(T.tooLarge)
    expect(post).not.toHaveBeenCalled()
  })

  it('文件读不懂时留在选文件这一步，写明原因', async () => {
    post.mockRejectedValueOnce(new ApiError(422, '第 1 行要写列名'))
    mount()
    pick()
    const alert = await screen.findByRole('alert')
    expect(within(alert).getByText('第 1 行要写列名')).toBeTruthy()
    expect(screen.getByRole('button', { name: T.pick })).toBeTruthy()
  })
})
