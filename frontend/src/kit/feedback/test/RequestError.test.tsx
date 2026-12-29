import type { ReactNode } from 'react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import {
  act,
  cleanup,
  fireEvent,
  render,
  renderHook,
  screen,
  waitFor,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import {
  ConfirmProvider,
  ErrorState,
  Form,
  FormDrawer,
  FormModal,
  Notice,
  PageState,
  useConfirm,
} from '@/kit'
import { Toaster } from '@/components/ui/sonner'
import { MemoryRouter } from '@/lib/router'
import { msg } from '@/i18n'
import { errorText, useAction } from '@/lib/query/action'
import { api } from '@/lib/request/client'
import { ApiError, parseErrorBody } from '@/lib/request/errors'

const id = 'req_3f9c2a1e4d6b708192a3b4c5'
const sameShortId = 'req_3f9c2a1e0000000000000000'
const message = '操作未完成（编号 3f9c2a1e），请稍后重试或把编号发给管理员'
const envelope = { error: { code: 'INTERNAL_ERROR', message, details: { requestId: id } } }
const failure = (details: Record<string, unknown>) =>
  parseErrorBody(
    500,
    { error: { code: 'INTERNAL_ERROR', message: 'private-cause', details }, requestId: id },
    'fallback',
  )
it.each([{ error: 'raw' }, { message: 'raw' }, { error: [] }, null])(
  '非标准错误不采用自由文本，不保留响应正文 %j',
  (raw) => {
    const error = parseErrorBody(422, raw, 'fallback')
    expect(error.message).toBe('fallback')
    expect(error).not.toHaveProperty('body')
  },
)
it('忽略错误结构外的请求编号，不向表单转交原始响应', () => {
  const error = parseErrorBody(
    422,
    {
      error: { code: 'BAD_REQUEST', message: '名称有误', details: { field: 'name' } },
      requestId: id,
    },
    'fallback',
  )
  expect(error).not.toHaveProperty('body')
  expect(error.fieldErrors).toEqual([{ field: 'name', message: '名称有误' }])
  expect(error.details).not.toHaveProperty('requestId')
})
const copyButton = () => screen.getByRole('button', { name: '复制请求编号' })
const write = vi.fn<(value: string) => Promise<void>>()
let user: ReturnType<typeof userEvent.setup>
let client: QueryClient

function Wrapper({ children }: { children: ReactNode }) {
  return (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <ConfirmProvider>{children}</ConfirmProvider>
        <Toaster />
      </QueryClientProvider>
    </MemoryRouter>
  )
}

beforeEach(() => {
  client = new QueryClient({ defaultOptions: { mutations: { retry: false } } })
  user = userEvent.setup()
  write.mockReset().mockResolvedValue(undefined)
  vi.spyOn(navigator, 'clipboard', 'get').mockReturnValue({
    writeText: write,
  } as unknown as Clipboard)
  vi.stubGlobal('fetch', vi.fn().mockRejectedValue(new TypeError('offline')))
  const computed = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => computed(el))
})
afterEach(() => {
  cleanup()
  client.clear()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

it('500 读取失败保留服务端短号和重试，Tab、Enter 只复制详情里的完整编号', async () => {
  vi.mocked(fetch).mockResolvedValueOnce(
    Response.json(envelope, { status: 500, headers: { 'X-Request-Id': id } }),
  )
  const error: unknown = await api.get('/synthetic').catch((e) => e)
  const retry = vi.fn()
  render(<ErrorState error={error} onRetry={retry} />, { wrapper: Wrapper })
  expect(screen.getByRole('alert').textContent).toContain(message)
  expect(document.body.textContent?.split('3f9c2a1e')).toHaveLength(2)
  expect(document.body.textContent).not.toContain(id)
  expect(write).not.toHaveBeenCalled()
  await user.tab()
  expect(document.activeElement).toBe(copyButton())
  await user.keyboard('{Enter}')
  expect(await screen.findByText('已复制')).toBeTruthy()
  expect(write.mock.calls).toEqual([[id]])
  expect(retry).not.toHaveBeenCalled()
  await user.tab()
  await user.keyboard(' ')
  expect(retry).toHaveBeenCalledOnce()
})

it('表单保留 errorText 字符串接口，空格复制不会触发表单提交', async () => {
  const text: string = errorText(failure({ requestId: id, cause: 'private-cause' }))
  const submit = vi.fn((e) => e.preventDefault())
  render(
    <form onSubmit={submit}>
      <Notice type="error">{text}</Notice>
    </form>,
  )
  expect(typeof text).toBe('string')
  expect(screen.getByRole('alert').textContent).toContain(message)
  expect(document.body.innerHTML).not.toContain('private-cause')
  await user.tab()
  await user.keyboard(' ')
  expect(write.mock.calls).toEqual([[id]])
  expect(submit).not.toHaveBeenCalled()
})

it.each([
  { name: 'FormModal', Container: FormModal },
  { name: 'FormDrawer', Container: FormDrawer },
])('$name 只在操作区提供一份可复制的错误，保留输入', async ({ Container }) => {
  const submit = vi.fn()
  render(
    <Container
      open
      title="修改"
      dirty
      error={errorText(failure({ requestId: id }))}
      onSubmit={submit}
      onClose={vi.fn()}
    >
      <input defaultValue="draft" />
    </Container>,
    { wrapper: Wrapper },
  )
  await user.click(await screen.findByRole('button', { name: '复制请求编号' }))
  expect(write.mock.calls).toEqual([[id]])
  expect(screen.getByDisplayValue('draft')).toBeTruthy()
  expect(submit).not.toHaveBeenCalled()
})

it('确认框失败后留在原处，复制不重新执行', async () => {
  const onOk = vi.fn().mockRejectedValue(failure({ requestId: id }))
  const { result } = renderHook(useConfirm, { wrapper: Wrapper })
  act(() => {
    void result.current({ title: '操作确认', okText: '执行', onOk })
  })
  await user.click(await screen.findByRole('button', { name: '执行' }))
  await user.click(await screen.findByRole('button', { name: '复制请求编号' }))
  expect(write.mock.calls).toEqual([[id]])
  expect(onOk).toHaveBeenCalledOnce()
  expect(screen.getByRole('dialog')).toBeTruthy()
})

it.each(['refused', 'missing'])('剪贴板 %s 时完整编号可手动复制并能重试', async (mode) => {
  if (mode === 'missing')
    vi.spyOn(navigator, 'clipboard', 'get').mockReturnValueOnce(undefined as unknown as Clipboard)
  else write.mockRejectedValueOnce(new Error('private-cause'))
  const submit = vi.fn((e) => e.preventDefault())
  render(
    <form onSubmit={submit}>
      <ErrorState error={failure({ requestId: id })} />
      <button>提交</button>
    </form>,
  )
  await user.click(copyButton())
  const manual = await screen.findByRole<HTMLInputElement>('textbox', { name: '完整请求编号' })
  expect(manual.readOnly).toBe(true)
  expect(manual.value).toBe(id)
  expect(document.activeElement).toBe(manual)
  expect([manual.selectionStart, manual.selectionEnd]).toEqual([0, id.length])
  await user.keyboard('{Enter}')
  expect(submit).not.toHaveBeenCalled()
  expect(screen.getByText(/请手动复制/)).toBeTruthy()
  expect(document.body.innerHTML).not.toContain('private-cause')
  expect(screen.queryByText('已复制')).toBeNull()
  await user.click(copyButton())
  expect(await screen.findByText('已复制')).toBeTruthy()
  expect(screen.queryByRole('textbox')).toBeNull()
  expect(write).toHaveBeenLastCalledWith(id)
})

it('相同短号切换后迟到的拒绝、旧复制状态及重复点击均不影响后一个编号', async () => {
  let reject!: () => void
  write.mockImplementationOnce(
    () =>
      new Promise((_, fail) => {
        reject = fail
      }),
  )
  const bar = (requestId?: string) => (
    <Notice type="error">{errorText(failure(requestId ? { requestId } : {}))}</Notice>
  )
  const { rerender } = render(bar(id))
  fireEvent.click(copyButton())
  fireEvent.click(copyButton())
  expect(write.mock.calls).toEqual([[id]])
  expect(screen.getByText('正在复制…')).toBeTruthy()
  rerender(bar(sameShortId))
  await act(async () => reject())
  expect(screen.queryByText('正在复制…')).toBeNull()
  expect(screen.queryByRole('textbox')).toBeNull()
  await user.click(copyButton())
  expect(write.mock.calls).toEqual([[id], [sameShortId]])
  expect(await screen.findByText('已复制')).toBeTruthy()
  rerender(bar(id))
  expect(screen.queryByText('已复制')).toBeNull()
  rerender(bar())
  expect(screen.queryByRole('button')).toBeNull()
  expect(document.body.textContent).not.toContain('3f9c2a1e')
})

it.each(['Z', 'A.b_3-01', 'Z'.repeat(128)])(
  '完整保留合法编号的大小写、标点和长度 %#',
  async (requestId) => {
    render(<PageState kind="error" description={errorText(failure({ requestId }))} />, {
      wrapper: Wrapper,
    })
    await user.click(copyButton())
    expect(write.mock.calls).toEqual([[requestId]])
  },
)

it('缺号时不从响应头、正文、短号或错误原因推断', async () => {
  vi.mocked(fetch).mockResolvedValueOnce(
    Response.json(
      { error: { code: 'INTERNAL_ERROR', message }, requestId: id },
      { status: 500, headers: { 'X-Request-Id': id } },
    ),
  )
  const error: unknown = await api.get('/synthetic').catch((e) => e)
  render(<ErrorState error={error} />)
  expect(screen.getByText(msg.common.errors.internal)).toBeTruthy()
  expect(screen.queryByRole('button')).toBeNull()
  expect(document.body.textContent).not.toContain('3f9c2a1e')
  expect(write).not.toHaveBeenCalled()
})

it.each(
  Object.entries({
    empty: '',
    null: null,
    number: 17,
    object: { value: id },
    array: [id],
    leadingSpace: ' ab',
    trailingSpace: 'abc ',
    newline: 'abc\n',
    crlf: 'x\r\ny',
    path: 'a/b',
    markup: '<tag>',
    multiple: 'a,b',
    prefix: '.a',
    bidi: 'a\u202eb',
    oversized: '0'.repeat(129),
    pat: 'hiops_pat_example',
    service: 'HIOPS_SA_example',
    jwt: 'eyJhb.example.synthetic',
  }),
)('异常编号 %s 不回显、不复制', (_label, requestId) => {
  const error = failure({ requestId })
  expect(errorText(error)).toBe(msg.common.errors.invalidRequestId)
  render(<ErrorState error={error} />)
  expect(screen.getByText(msg.common.errors.invalidRequestId)).toBeTruthy()
  expect(screen.queryByRole('button')).toBeNull()
  expect(document.body.innerHTML).not.toContain('private-cause')
  expect(write).not.toHaveBeenCalled()
})

it('普通短号文案、其他提示及客户端崩溃编号不产生复制动作', () => {
  const text = errorText(failure({ requestId: id }))
  render(
    <>
      <Notice type="error">{message}</Notice>
      <Notice type="warning">{text}</Notice>
      <PageState kind="crash" code="client-42" />
    </>,
    { wrapper: Wrapper },
  )
  expect(screen.getByText('client-42')).toBeTruthy()
  expect(screen.queryByRole('button')).toBeNull()
})

it('两个相同短号的表单提示各自保留完整编号，移除一条不影响另一条', async () => {
  const entry = (requestId: string) => (
    <Notice key={requestId} type="error">
      {errorText(failure({ requestId }))}
    </Notice>
  )
  const { rerender } = render(
    <>
      {entry(id)}
      {entry(sameShortId)}
    </>,
  )
  const [first, second] = screen.getAllByRole('button', { name: '复制请求编号' })
  await user.click(second)
  await user.click(first)
  rerender(<>{entry(sameShortId)}</>)
  await user.click(copyButton())
  expect(write.mock.calls).toEqual([[sameShortId], [id], [sameShortId]])
})

it('切为 403 和网络失败后恢复原说明及各自的重试策略', async () => {
  const { rerender } = render(<ErrorState error={failure({ requestId: id })} />)
  await user.click(copyButton())
  rerender(
    <ErrorState
      error={new ApiError(403, '需要实施权限', 'FORBIDDEN', { requestId: id })}
      onRetry={vi.fn()}
    />,
  )
  expect(screen.getByText('需要实施权限')).toBeTruthy()
  expect(screen.queryByRole('button')).toBeNull()
  const network: unknown = await api.get('/synthetic').catch((e) => e)
  rerender(<ErrorState error={network} onRetry={vi.fn()} />)
  expect(screen.getByText(msg.common.errors.network)).toBeTruthy()
  expect(screen.getByRole('button', { name: '重试' })).toBeTruthy()
  expect(document.body.textContent).not.toMatch(/3f9c2a1e|已复制|offline/)
  expect(write.mock.calls).toEqual([[id]])
})

it('行内操作失败只发一条可复制提示，同一操作下一次失败时更新', async () => {
  const fn = vi
    .fn()
    .mockRejectedValueOnce(failure({ requestId: id }))
    .mockRejectedValueOnce(failure({}))
  const { result } = renderHook(() => useAction(fn), { wrapper: Wrapper })
  act(() => result.current.mutate())
  await user.click(await screen.findByRole('button', { name: '复制请求编号' }))
  expect(screen.getByRole('alert').textContent).toContain(message)
  expect(write.mock.calls).toEqual([[id]])
  act(() => result.current.mutate())
  await screen.findByText(msg.common.errors.internal)
  expect(screen.queryByRole('button')).toBeNull()
  expect(document.body.textContent).not.toContain('3f9c2a1e')
})

it('422 仍定位嵌套字段，500 不采纳伪造的字段，关闭浮层时只留表单错误', async () => {
  const fields = [{ field: 'steps[2].timeout', message: '请填写超时时间' }]
  const fn = vi
    .fn()
    .mockRejectedValueOnce(
      new ApiError(422, '校验未通过', 'VALIDATION_FAILED', { fields, requestId: id }),
    )
    .mockRejectedValueOnce(
      failure({ requestId: id, fields: [{ field: 'name', message: 'private-cause' }] }),
    )
  function Editor() {
    const [form] = Form.useForm()
    const action = useAction(fn, { form, errorToast: false })
    return (
      <Form form={form}>
        <Form.Item name={['steps', 2, 'timeout']} label="超时">
          <input />
        </Form.Item>
        <Form.Item name="name" label="名称">
          <input />
        </Form.Item>
        {action.isError && <Notice type="error">{errorText(action.error)}</Notice>}
        <button type="button" onClick={() => action.mutate()}>
          保存
        </button>
      </Form>
    )
  }
  render(<Editor />, { wrapper: Wrapper })
  await user.click(screen.getByText('保存'))
  expect(await screen.findByText('请填写超时时间')).toBeTruthy()
  expect(screen.getByLabelText('超时').getAttribute('aria-invalid')).toBe('true')
  expect(screen.getByText('校验未通过')).toBeTruthy()
  expect(screen.queryByText('复制请求编号')).toBeNull()
  await user.click(screen.getByText('保存'))
  await waitFor(() => expect(copyButton()).toBeTruthy())
  expect(document.body.textContent).not.toContain('private-cause')
  expect(screen.getByLabelText('名称').getAttribute('aria-invalid')).not.toBe('true')
  expect(screen.getAllByText(message)).toHaveLength(1)
})
