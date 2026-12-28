import { useState } from 'react'
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { createMemoryRouter, Outlet, RouterProvider, useNavigate } from '@/lib/router'
import { msg } from '@/i18n'
import { TestShell } from '@/testing/shell'
import { FormDrawer, FormModal, FormNavigation, Input, useUnsavedGuard } from '@/kit'

const C = msg.common
const prior = '/console/env/lab/home'
const edit = '/console/env/lab/edit'
const other = '/console/env/b/edit'

function mount(kind: 'drawer' | 'modal' = 'drawer', pageDraft = false, submitDisabled = false) {
  const cancelRequest = vi.fn()
  const Form = kind === 'drawer' ? FormDrawer : FormModal
  function Editor() {
    const [value, setValue] = useState('')
    const [open, setOpen] = useState(true)
    const go = useNavigate()
    useUnsavedGuard(pageDraft, cancelRequest)
    return (
      <Form
        open={open}
        title="编辑"
        dirty={!!value}
        submitDisabled={submitDisabled}
        onClose={() => setOpen(false)}
        onSubmit={() => {
          setOpen(false)
          void go(other)
        }}
      >
        <Input aria-label="名称" value={value} onChange={(e) => setValue(e.target.value)} />
      </Form>
    )
  }
  const router = createMemoryRouter(
    [
      {
        element: (
          <FormNavigation>
            <Outlet />
          </FormNavigation>
        ),
        children: [
          { path: prior, element: <div>列表</div> },
          { path: edit, element: <Editor /> },
          { path: other, element: <div>新环境</div> },
        ],
      },
    ],
    { initialEntries: [prior, edit] },
  )
  render(
    <TestShell>
      <RouterProvider router={router} />
    </TestShell>,
  )
  const type = () =>
    fireEvent.change(screen.getByRole('textbox', { name: '名称' }), { target: { value: '草稿' } })
  const go = async (to: number | string) => {
    await act(async () => {
      if (typeof to === 'number') await router.navigate(to)
      else await router.navigate(to)
    })
  }
  return { router, cancelRequest, type, go }
}

function blockedOnReload() {
  const event = new Event('beforeunload', { cancelable: true })
  window.dispatchEvent(event)
  return event.defaultPrevented
}

afterEach(cleanup)

it.each(['drawer', 'modal'] as const)('%s 禁用保存时仍能改输入、取消并保护草稿', async (kind) => {
  const { type } = mount(kind, false, true)
  const button = screen.getByRole('button', { name: C.save }) as HTMLButtonElement
  expect(button.disabled).toBe(true)
  fireEvent.click(button)
  type()
  expect(screen.getByDisplayValue('草稿')).toBeTruthy()
  fireEvent.click(screen.getByRole('button', { name: C.cancel }))
  fireEvent.click(await screen.findByRole('button', { name: C.leave }))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
})

it.each(['drawer', 'modal'] as const)('%s 编辑时保护后退和刷新，同页换视图不询问', async (kind) => {
  const { router, go, type } = mount(kind)
  expect(blockedOnReload()).toBe(false)
  type()
  expect(blockedOnReload()).toBe(true)
  await go(edit + '?view=hex')
  expect(router.state.location.search).toBe('?view=hex')
  expect(screen.queryByText(C.leaveTitle)).toBeNull()
  await go(-2)
  fireEvent.click(await screen.findByRole('button', { name: C.continueEditing }))
  await waitFor(() => expect(screen.queryByText(C.leaveTitle)).toBeNull())
  expect(router.state.location.pathname).toBe(edit)
  expect(screen.getByDisplayValue('草稿')).toBeTruthy()
  await go(-2)
  fireEvent.click(await screen.findByRole('button', { name: C.leave }))
  await screen.findByText('列表')
  expect(blockedOnReload()).toBe(false)
})

it('页面与抽屉同时有修改只问一次，确认后才取消在途请求', async () => {
  const { go, type, cancelRequest } = mount('drawer', true)
  type()
  await go(other)
  fireEvent.click(await screen.findByRole('button', { name: C.continueEditing }))
  await waitFor(() => expect(screen.queryByText(C.leaveTitle)).toBeNull())
  expect(cancelRequest).not.toHaveBeenCalled()
  await go(other)
  fireEvent.click(await screen.findByRole('button', { name: C.leave }))
  await screen.findByText('新环境')
  expect(cancelRequest).toHaveBeenCalledTimes(1)
  expect(screen.queryByText(C.leaveTitle)).toBeNull()
  expect(blockedOnReload()).toBe(false)
})

it('提交后关闭并同步跳转，不再询问已保存的输入', async () => {
  const { type } = mount()
  type()
  fireEvent.click(screen.getByRole('button', { name: C.save }))
  await screen.findByText('新环境')
  expect(screen.queryByText(C.leaveTitle)).toBeNull()
  expect(blockedOnReload()).toBe(false)
})
