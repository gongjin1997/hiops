// FormEditor：保存、字段报错、没保存就离开时的确认、成功后刷新
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { msg } from '@/i18n'
import { Form, FormEditor, Input } from '@/kit'
import { ApiError } from '@/lib/request/errors'
import { TestShell } from '@/testing/shell'

afterEach(cleanup)

type Values = { name: string; note: string }

function mount(save: (v: Values) => Promise<unknown>, as: 'modal' | 'drawer' = 'drawer') {
  const client = new QueryClient()
  const invalidate = vi.spyOn(client, 'invalidateQueries')
  const onClose = vi.fn()
  const Page = () => {
    const [form] = Form.useForm<Values>()
    return (
      <FormEditor<Values, unknown>
        as={as}
        title="编辑"
        form={form}
        initial={{ name: '甲', note: '' }}
        save={save}
        saved="已保存"
        fieldMap={(f) => (f === 'names[0]' ? 'name' : f)}
        invalidate={[['rows']]}
        onClose={onClose}
      >
        <Form.Item name="name" label="名称" rules={[{ required: true, message: '请填写名称' }]}>
          <Input />
        </Form.Item>
      </FormEditor>
    )
  }
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <Page />
      </QueryClientProvider>
    </TestShell>,
  )
  return { onClose, invalidate }
}
const input = () => screen.getByRole<HTMLInputElement>('textbox', { name: '名称' })
const click = (name: string) => fireEvent.click(screen.getByRole('button', { name }))
const invalid = (fields: { field: string; message: string }[]) =>
  new ApiError(422, '不能保存', 'VALIDATION_FAILED', { fields })

it('没填好不提交；保存成功后刷新指定的查询并关闭', async () => {
  const save = vi.fn(async (v: Values) => v)
  const { onClose, invalidate } = mount(save)
  fireEvent.change(input(), { target: { value: '' } })
  click(msg.common.save)
  expect(await screen.findByText('请填写名称')).toBeTruthy()
  expect(save).not.toHaveBeenCalled()
  fireEvent.change(input(), { target: { value: '乙' } })
  click(msg.common.save)
  await waitFor(() => expect(onClose).toHaveBeenCalledOnce())
  expect(save.mock.calls[0]![0]).toMatchObject({ name: '乙' })
  expect(invalidate).toHaveBeenCalledWith({ queryKey: ['rows'] })
})

it('服务端说的字段标在输入框下面，对不上字段的写在底部，不重复写', async () => {
  const { onClose } = mount(async () => {
    throw invalid([
      { field: 'names[0]', message: '名称重复' },
      { field: 'other', message: '环境已停用' },
    ])
  })
  click(msg.common.save)
  expect(await screen.findByText('名称重复')).toBeTruthy()
  expect(await screen.findByText('环境已停用')).toBeTruthy()
  expect(screen.getAllByText('名称重复')).toHaveLength(1)
  expect(input().getAttribute('aria-invalid')).toBe('true')
  expect(onClose).not.toHaveBeenCalled()
})

it('保存途中再点不会发第二次', async () => {
  let done!: () => void
  const save = vi.fn(() => new Promise<void>((resolve) => (done = resolve)))
  const { onClose } = mount(save)
  click(msg.common.save)
  await waitFor(() => expect(save).toHaveBeenCalledOnce())
  fireEvent.submit(input().closest('form')!)
  expect(save).toHaveBeenCalledOnce()
  await act(async () => done())
  await waitFor(() => expect(onClose).toHaveBeenCalledOnce())
})

it('改过没保存就关，先问一句', async () => {
  const { onClose } = mount(async () => undefined)
  fireEvent.change(input(), { target: { value: '乙' } })
  click(msg.common.cancel)
  const ask = await screen.findByRole('dialog', { name: msg.common.leaveTitle })
  expect(onClose).not.toHaveBeenCalled()
  fireEvent.click(within(ask).getByRole('button', { name: msg.common.leave }))
  await waitFor(() => expect(onClose).toHaveBeenCalledOnce())
})

const canLeave = () => window.dispatchEvent(new Event('beforeunload', { cancelable: true }))

it.each(['modal', 'drawer'] as const)(
  '保存成功后即使路由还没卸载 %s，也不再保护这份草稿',
  async (as) => {
    const { onClose } = mount(async (values) => values, as)
    fireEvent.change(input(), { target: { value: '已提交' } })
    expect(canLeave()).toBe(false)
    click(msg.common.save)
    await waitFor(() => expect(onClose).toHaveBeenCalledOnce())
    await waitFor(() =>
      expect(screen.queryByRole('textbox')?.hasAttribute('disabled')).not.toBe(true),
    )
    expect(canLeave()).toBe(true)
  },
)

it('保存失败仍拦截离开，明确放弃后等路由返回时不再重复询问', async () => {
  const { onClose } = mount(async () => {
    throw invalid([{ field: 'name', message: '名称冲突' }])
  }, 'modal')
  fireEvent.change(input(), { target: { value: '新名称' } })
  click(msg.common.save)
  await screen.findByText('名称冲突')
  expect(canLeave()).toBe(false)
  click(msg.common.cancel)
  const ask = await screen.findByRole('dialog', { name: msg.common.leaveTitle })
  fireEvent.click(within(ask).getByRole('button', { name: msg.common.leave }))
  await waitFor(() => expect(onClose).toHaveBeenCalledOnce())
  expect(canLeave()).toBe(true)
})
