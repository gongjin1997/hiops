import { afterEach, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { ReasonModal } from '@/kit'

afterEach(cleanup)

it('必填时空理由不能提交', async () => {
  const submit = vi.fn()
  render(
    <ReasonModal
      open
      title="跳过"
      submitText="确认跳过"
      onClose={() => undefined}
      onSubmit={submit}
    />,
  )
  const dialog = within(await screen.findByRole('dialog'))
  fireEvent.click(dialog.getByRole('button', { name: '确认跳过' }))
  expect(await dialog.findByText('请填写理由')).toBeTruthy()
  expect(submit).not.toHaveBeenCalled()
})

it('选填时空着也能提交，填了就去掉首尾空白', async () => {
  const submit = vi.fn()
  const { rerender } = render(
    <ReasonModal
      open
      optional
      title="跳过"
      submitText="确认跳过"
      onClose={() => undefined}
      onSubmit={submit}
    />,
  )
  const dialog = within(await screen.findByRole('dialog'))
  expect(dialog.getByPlaceholderText('可以不填；填了会记进审计日志')).toBeTruthy()
  fireEvent.click(dialog.getByRole('button', { name: '确认跳过' }))
  await waitFor(() => expect(submit).toHaveBeenCalledWith(''))
  rerender(
    <ReasonModal
      open={false}
      optional
      title="跳过"
      submitText="确认跳过"
      onClose={() => undefined}
      onSubmit={submit}
    />,
  )
  rerender(
    <ReasonModal
      open
      optional
      title="跳过"
      submitText="确认跳过"
      onClose={() => undefined}
      onSubmit={submit}
    />,
  )
  const again = within(await screen.findByRole('dialog'))
  fireEvent.change(again.getByRole('textbox'), { target: { value: '  已核对  ' } })
  fireEvent.click(again.getByRole('button', { name: '确认跳过' }))
  await waitFor(() => expect(submit).toHaveBeenLastCalledWith('已核对'))
})
