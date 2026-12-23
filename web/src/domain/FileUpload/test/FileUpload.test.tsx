import { StrictMode, createRef } from 'react'
import { afterEach, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { ApiError } from '@/lib/request/errors'
import { FileUpload, type UploadItem, type UploadRequest } from '../FileUpload'

afterEach(cleanup)

function sample(name: string, content = 'abc', type = 'text/plain', lastModified = 1) {
  return new File([content], name, { type, lastModified })
}

const input = () => document.querySelector<HTMLInputElement>('input[type="file"]')!
const zone = () => screen.getByRole('button', { name: '拖入文件，或点击选择' })
const select = (...files: File[]) => fireEvent.change(input(), { target: { files } })
const drop = (...files: File[]) =>
  fireEvent.drop(zone(), { dataTransfer: { types: ['Files'], files } })
const action = (name: string) => screen.getByRole('button', { name })
const rows = () => screen.queryAllByRole('listitem')

function receiver() {
  const attempts: (UploadRequest & {
    file: File
    resolve: (v: string) => void
    reject: (error: unknown) => void
  })[] = []
  const upload = (file: File, request: UploadRequest) =>
    new Promise<string>((resolve, reject) => {
      attempts.push({ file, ...request, resolve, reject })
    })
  return { upload, attempts }
}

it('事先展示类型与大小，键盘可打开原生选择器，选择后允许重选', async () => {
  const user = userEvent.setup()
  const { upload, attempts } = receiver()
  render(<FileUpload maxBytes={1024} accept=".txt" upload={upload} />)
  expect(zone().textContent).toContain('.txt')
  expect(zone().textContent).toContain('1.0 KiB')
  const spy = vi.spyOn(input(), 'click')
  await user.tab()
  expect(document.activeElement).toBe(zone())
  await user.keyboard('{Enter} ')
  expect(spy).toHaveBeenCalledTimes(2)
  const file = sample('a.txt')
  await user.upload(input(), file)
  expect(attempts[0].file).toBe(file)
  expect(input().value).toBe('')
})

it('对话框模式仅提供普通按钮，取消选择不改变队列', () => {
  const { upload, attempts } = receiver()
  render(<FileUpload maxBytes={100} variant="button" upload={upload} />)
  expect(action('选择文件').getAttribute('type')).toBe('button')
  expect(screen.queryByText('拖入文件，或点击选择')).toBeNull()
  select()
  expect(attempts).toHaveLength(0)
})

it('同批和跨入口按名称、大小和修改时间去重，不吞同名新版本', () => {
  const { upload, attempts } = receiver()
  render(
    <StrictMode>
      <FileUpload maxBytes={25} upload={upload} />
    </StrictMode>,
  )
  const file = sample('a.txt')
  expect(drop(file, file)).toBe(false)
  select(sample('a.txt'), sample('a.txt', 'abc', 'text/plain', 2), sample('a.txt', 'abcd'))
  expect(attempts).toHaveLength(3)
  expect(rows()).toHaveLength(3)
  expect(screen.getByText('已跳过 1 个重复文件')).toBeTruthy()
})

it('拖入和选择共用大小与类型校验，匹配扩展名、MIME 和通配符，等于上限有效', () => {
  const { upload, attempts } = receiver()
  render(<FileUpload maxBytes={3} accept=".tar.gz, IMAGE/*, text/plain" upload={upload} />)
  drop(sample('a.TAR.GZ', 'abc', ''), sample('b.png', 'a', 'image/png'), sample('c.txt'))
  select(sample('d.png', 'long', 'image/png'), sample('e.txt.exe', 'a', 'application/octet-stream'))
  expect(attempts.map((a) => a.file.name)).toEqual(['a.TAR.GZ', 'b.png', 'c.txt'])
  expect(rows()).toHaveLength(5)
  expect(within(rows()[3]).getByRole('alert').textContent).toContain('超出上限 1 B')
  expect(within(rows()[4]).getByRole('alert').textContent).toContain('文件类型不符')
  expect(screen.queryByText('重试')).toBeNull()
  fireEvent.click(action('移除 e.txt.exe'))
  expect(rows()).toHaveLength(4)
})

it('单文件模式不接受多文件拖放，不覆盖已有内容', () => {
  const { upload, attempts } = receiver()
  render(<FileUpload multiple={false} maxBytes={12} upload={upload} />)
  expect(input().multiple).toBe(false)
  drop(sample('a'), sample('b'))
  expect(attempts).toHaveLength(0)
  select(sample('b'))
  drop(sample('a'))
  expect(attempts.map((a) => a.file.name)).toEqual(['b'])
  expect(screen.getByText(/请只选择一个文件/)).toBeTruthy()
})

it('无有效进度时只显示上传中，收到全部传输量也要等回执', async () => {
  const { upload, attempts } = receiver()
  render(<FileUpload maxBytes={12} upload={upload} />)
  select(sample('a'))
  const job = attempts[0]
  act(() => {
    for (const [n, total] of [
      [1, 0],
      [-1, 4],
      [5, 4],
      [NaN, 2],
      [1, Infinity],
    ])
      job.onProgress(n, total)
  })
  expect(screen.queryByRole('progressbar')).toBeNull()
  expect(screen.queryByText(/%/)).toBeNull()
  expect(screen.getByText('上传中')).toBeTruthy()
  act(() => {
    job.onProgress(2, 3)
    job.onProgress(1, 3)
  })
  expect(screen.getByRole('progressbar', { name: 'a' }).getAttribute('aria-valuenow')).toBe('66')
  act(() => job.onProgress(3, 3))
  expect(screen.getByText('等待确认')).toBeTruthy()
  expect(screen.queryByText('已上传')).toBeNull()
  await act(async () => job.reject(new ApiError(503, '服务暂不可用')))
  expect(screen.getByRole('alert').textContent).toBe('服务暂不可用')
  expect(screen.queryByText('已上传')).toBeNull()
})

it('不同文件独立回读，失败只重试本行，忽略上一次的进度', async () => {
  const { upload, attempts } = receiver()
  let last: readonly UploadItem<string>[] = []
  render(
    <FileUpload
      maxBytes={256}
      upload={upload}
      onChange={(items) => {
        last = items
      }}
    />,
  )
  drop(sample('a'), sample('b'))
  await act(async () => {
    attempts[1].resolve('ok-b')
    attempts[0].onProgress(2, 3)
    attempts[0].reject(
      new ApiError(422, '校验失败', '', { fields: [{ field: 'file', message: '文件已存在' }] }),
    )
  })
  expect(within(rows()[0]).getByRole('alert').textContent).toBe('文件已存在')
  expect(within(rows()[1]).queryByRole('alert')).toBeNull()
  fireEvent.click(action('重试 a'))
  expect(attempts).toHaveLength(3)
  expect(attempts[2].file).toBe(attempts[0].file)
  expect(attempts[2].signal).not.toBe(attempts[0].signal)
  act(() => attempts[0].onProgress(3, 3))
  expect(screen.queryByRole('progressbar')).toBeNull()
  expect(screen.queryByRole('alert')).toBeNull()
  await act(async () => attempts[2].resolve('ok-a'))
  expect(last.map((v) => [v.status, v.result])).toEqual([
    ['uploaded', 'ok-a'],
    ['uploaded', 'ok-b'],
  ])
  fireEvent.click(action('移除 a'))
  expect(last.map((v) => v.result)).toEqual(['ok-b'])
  expect(document.activeElement).toBe(action('移除 b'))
  fireEvent.click(action('移除 b'))
  expect(document.activeElement).toBe(zone())
})

it('中止只触发一个信号，重试后旧成功与旧进度不能覆盖新尝试', async () => {
  const { upload, attempts } = receiver()
  render(<FileUpload maxBytes={12} upload={upload} />)
  drop(sample('a'), sample('b'))
  fireEvent.click(action('中止 a'))
  expect(attempts.map((a) => a.signal.aborted)).toEqual([true, false])
  expect(screen.getByText('已中止')).toBeTruthy()
  fireEvent.click(action('重试 a'))
  await act(async () => {
    attempts[2].onProgress(1, 4)
    attempts[0].onProgress(4, 4)
    attempts[0].resolve('late')
  })
  expect(screen.getByText('25%')).toBeTruthy()
  expect(screen.queryByText('已上传')).toBeNull()
  expect(action('中止 a')).toBeTruthy()
})

it('中止后移除再选同一文件，原请求拒绝不会污染新行', async () => {
  const { upload, attempts } = receiver()
  render(<FileUpload maxBytes={12} upload={upload} />)
  const file = sample('same')
  select(file)
  fireEvent.click(action('中止 same'))
  fireEvent.click(action('移除 same'))
  select(file)
  await act(async () => attempts[0].reject(new Error('late')))
  expect(screen.queryByRole('alert')).toBeNull()
  expect(attempts).toHaveLength(2)
  expect(action('中止 same')).toBeTruthy()
})

it('切换 key 和卸载时中止所有在途请求，忽略旧作用域回调', async () => {
  const { upload, attempts } = receiver()
  const onChange = vi.fn()
  const view = (key: string) => (
    <FileUpload key={key} maxBytes={64} upload={upload} onChange={onChange} />
  )
  const { rerender, unmount } = render(view('A'))
  select(sample('a'), sample('b'))
  rerender(view('B'))
  expect(attempts.every((a) => a.signal.aborted)).toBe(true)
  expect(rows()).toHaveLength(0)
  select(sample('a'))
  const calls = onChange.mock.calls.length
  unmount()
  expect(attempts[2].signal.aborted).toBe(true)
  await act(async () => {
    for (const a of attempts) {
      a.onProgress(1, 2)
      a.resolve('x')
    }
  })
  expect(onChange.mock.calls).toHaveLength(calls)
})

it('禁用后不可选择、拖入或重试，但在途任务可以中止', () => {
  const { upload, attempts } = receiver()
  const view = (reason?: string) => (
    <FileUpload maxBytes={12} upload={upload} disabledReason={reason} />
  )
  const { rerender } = render(view())
  select(sample('first'))
  rerender(view('请先选择目标'))
  expect(input().disabled).toBe(true)
  expect(screen.getByText('请先选择目标')).toBeTruthy()
  drop(sample('dropped'))
  select(sample('selected'))
  fireEvent.click(action('中止 first'))
  expect(action('重试 first').hasAttribute('disabled')).toBe(true)
  expect(attempts).toHaveLength(1)
})

it('同步异常不回显原始异常，重试时重新检查当前限制', () => {
  const upload = vi.fn((): Promise<void> => {
    throw new Error('transport-private-detail')
  })
  const { rerender } = render(<FileUpload maxBytes={12} upload={upload} />)
  select(sample('a'))
  expect(screen.getByRole('alert').textContent).not.toContain('transport-private-detail')
  rerender(<FileUpload maxBytes={2} upload={upload} />)
  fireEvent.click(action('重试 a'))
  expect(screen.getByRole('alert').textContent).toContain('文件过大')
  expect(upload).toHaveBeenCalledTimes(1)
})

it('无进度回调时等待回执，不为成功、失败或空文件补造百分比', async () => {
  const { upload, attempts } = receiver()
  render(<FileUpload maxBytes={1024} upload={upload} />)
  select(sample('zero', ''), sample('one'))
  act(() => attempts[0].onProgress(0, 0))
  expect(screen.queryByRole('progressbar')).toBeNull()
  await act(async () => {
    attempts[0].resolve('zero-received')
    attempts[1].reject(new Error('network'))
  })
  expect(screen.getByText('已上传')).toBeTruthy()
  expect(screen.getByText('上传失败')).toBeTruthy()
  expect(screen.queryByText(/%/)).toBeNull()
})

it('移除失败项仅清理这一行，不重发，不会中止其他文件', async () => {
  const { upload, attempts } = receiver()
  render(<FileUpload maxBytes={32} upload={upload} />)
  drop(sample('bad'), sample('still-active'))
  await act(async () => attempts[0].reject(new ApiError(503, '暂不可用')))
  fireEvent.click(action('移除 bad'))
  expect(screen.queryByRole('alert')).toBeNull()
  expect(attempts).toHaveLength(2)
  expect(attempts[1].signal.aborted).toBe(false)
  expect(document.activeElement).toBe(action('中止 still-active'))
})

it('调用方没有返回任务时不显示上传成功', () => {
  const upload = vi.fn(() => undefined as unknown as Promise<void>)
  render(<FileUpload maxBytes={100} upload={upload} />)
  select(sample('example.txt'))
  expect(screen.getByRole('alert').textContent).toContain('未收到成功回执')
  expect(screen.queryByText('已上传')).toBeNull()
  expect(screen.queryByRole('progressbar')).toBeNull()
})

it('validate 拒绝的 0 B 空文件标为 invalid、不发起上传也不提供重试，triggerRef 指向触发按钮', () => {
  const { upload, attempts } = receiver()
  const ref = createRef<HTMLButtonElement>()
  render(
    <FileUpload
      maxBytes={1024}
      triggerRef={ref}
      validate={(f) => (f.size === 0 ? '文件不能为空，请移除后重新选择。' : undefined)}
      upload={upload}
    />,
  )
  expect(ref.current).toBe(zone())
  select(sample('empty.tgz', ''))
  expect(attempts).toHaveLength(0)
  expect(rows()).toHaveLength(1)
  expect(rows()[0].getAttribute('data-state')).toBe('invalid')
  expect(within(rows()[0]).getByRole('alert').textContent).toBe('文件不能为空，请移除后重新选择。')
  expect(screen.queryByRole('button', { name: /重试/ })).toBeNull()
  fireEvent.click(action('移除 empty.tgz'))
  expect(rows()).toHaveLength(0)
  expect(document.activeElement).toBe(ref.current)
})
