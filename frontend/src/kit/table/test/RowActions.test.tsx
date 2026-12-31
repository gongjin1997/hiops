import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { Button } from '@/kit'
import { createMemoryRouter, RouterProvider, useNavigate } from '@/lib/router'
import { msg } from '@/i18n'
import { ConfirmProvider, DataTable, LOADED, RowActions, useConfirm, type Column } from '@/kit'

interface RowItem {
  id: string
  name: string
}

const ROWS: RowItem[] = [
  { id: 'r1', name: '失败堆栈一' },
  { id: 'r2', name: '失败堆栈二' },
]

function keydown(
  target: Element,
  key: 'Enter' | 'Tab' | 'ArrowDown' | 'Escape',
  codeMap = { Enter: 13, Tab: 9, ArrowDown: 40, Escape: 27 },
) {
  const code = codeMap[key]
  fireEvent.keyDown(target, { key, code: key, keyCode: code, which: code })
}

function Harness({
  onDeploy,
  onRetry,
}: {
  onDeploy: (id: string) => void
  onRetry: (id: string) => void
}) {
  const confirm = useConfirm()
  const navigate = useNavigate()

  const cols: Column<RowItem>[] = [
    { key: 'name', title: '名称', dataIndex: 'name' },
    {
      key: 'ops',
      title: '操作',
      width: 196,
      render: (_, r) => (
        <RowActions
          max={2}
          actions={[
            { key: 'detail', label: '详情', onClick: () => undefined },
            {
              key: 'deploy',
              label: '部署选定版本',
              onClick: () => {
                onDeploy(r.id)
                void navigate(`/deploy/${r.id}`)
              },
            },
            {
              key: 'retry',
              label: '重试失败步骤',
              onClick: () => {
                void confirm({
                  title: `确认重试 ${r.name}`,
                  content: '将重新执行失败步骤',
                  okText: '确认重试',
                  onOk: () => onRetry(r.id),
                })
              },
            },
          ]}
        />
      ),
    },
  ]

  return (
    <div>
      <Button>外部按钮</Button>
      <DataTable<RowItem>
        columns={cols}
        rowKey={(r) => r.id}
        data={ROWS}
        query={LOADED}
        variant="inset"
        noFoot
        empty={{ title: '空' }}
      />
    </div>
  )
}

function NextRoute() {
  return (
    <div>
      <Button autoFocus>目标页首按钮</Button>
      <span>已进入部署页</span>
    </div>
  )
}

function mount(handlers = { onDeploy: vi.fn(), onRetry: vi.fn() }) {
  const router = createMemoryRouter(
    [
      { path: '/', element: <Harness onDeploy={handlers.onDeploy} onRetry={handlers.onRetry} /> },
      { path: '/deploy/:id', element: <NextRoute /> },
    ],
    { initialEntries: ['/'] },
  )
  const view = render(
    <>
      <ConfirmProvider>
        <RouterProvider router={router} />
      </ConfirmProvider>
    </>,
  )
  return { ...view, router, ...handlers }
}

function rowMore(name: string) {
  const row = screen.getByText(name).closest('tr')!
  return within(row).getByRole<HTMLButtonElement>('button', { name: msg.common.more })
}

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
})

describe('RowActions 行内更多菜单键盘回焦与不抢焦回归', () => {
  it('只有一个操作时直接显示，危险操作也不藏进只有一项的“更多”', () => {
    const onClick = vi.fn()
    render(
      <RowActions actions={[false, { key: 'revoke', label: '撤销', danger: true, onClick }]} />,
    )
    expect(screen.queryByRole('button', { name: msg.common.more })).toBeNull()
    const revoke = screen.getByRole('button', { name: '撤销' })
    // 平时不红，免得一列红字盖过失败的行；悬停、聚焦、按下才变
    expect(revoke.classList.contains('text-destructive')).toBe(false)
    expect(revoke.classList.contains('hover:text-destructive')).toBe(true)
    expect(revoke.classList.contains('focus-visible:text-destructive')).toBe(true)
    fireEvent.click(revoke)
    expect(onClick).toHaveBeenCalledTimes(1)
  })

  it('危险链接悬停时和普通操作分得开，禁用时不能进入详情；没有能做的就空着', () => {
    const action = { key: 'remove', to: '/remove', label: '移除', danger: true }
    const router = createMemoryRouter([
      {
        path: '/',
        element: (
          <>
            <RowActions actions={[action]} />
            <RowActions actions={[{ ...action, label: '查看', danger: false }]} />
            <RowActions
              actions={[{ ...action, label: '禁用', disabled: true, disabledReason: '使用中' }]}
            />
          </>
        ),
      },
    ])
    render(<RouterProvider router={router} />)
    const red = (el: HTMLElement) => el.classList.contains('hover:text-destructive')
    expect(red(screen.getByRole('link', { name: '移除' }))).toBe(true)
    expect(red(screen.getByRole('link', { name: '查看' }))).toBe(false)
    const disabled = screen.getByRole('button', { name: '禁用' })
    expect(red(disabled)).toBe(true)
    expect(disabled.hasAttribute('disabled')).toBe(true)
    expect(screen.queryByRole('link', { name: '禁用' })).toBeNull()
    const { container } = render(<RowActions actions={[false, null]} />)
    expect(container.childElementCount).toBe(0)
  })

  it('多行触发器支持直接 Esc 与进入菜单项后 Esc 均回到同一行触发器', async () => {
    const { onDeploy, onRetry } = mount()

    for (const rowName of ['失败堆栈一', '失败堆栈二']) {
      const trigger = rowMore(rowName)
      expect(trigger.getAttribute('aria-haspopup')).toBe('menu')
      expect(trigger.getAttribute('aria-expanded')).toBe('false')

      // 1. 直接打开后按 Esc，保持焦点在同一行触发器
      trigger.focus()
      fireEvent.click(trigger)
      const menu1 = await screen.findByRole('menu')
      expect(trigger.getAttribute('aria-expanded')).toBe('true')
      expect(trigger.getAttribute('aria-controls')).toBe(menu1.id)
      keydown(trigger, 'Escape')
      await waitFor(() => expect(trigger.getAttribute('aria-expanded')).toBe('false'))
      expect(document.activeElement).toBe(trigger)

      // 2. 打开后焦点进入菜单并移到下一项，按 Esc 关闭菜单并回到同一行触发器
      fireEvent.click(trigger)
      const menu2 = await screen.findByRole('menu')
      const firstItem = within(menu2).getByRole('menuitem', { name: '部署选定版本' })
      const secondItem = within(menu2).getByRole('menuitem', { name: '重试失败步骤' })
      firstItem.focus()
      expect(document.activeElement).toBe(firstItem)
      secondItem.focus()
      expect(document.activeElement).toBe(secondItem)
      keydown(secondItem, 'Escape')
      await waitFor(() => expect(trigger.getAttribute('aria-expanded')).toBe('false'))
      expect(document.activeElement).toBe(trigger)
    }

    expect(onDeploy).not.toHaveBeenCalled()
    expect(onRetry).not.toHaveBeenCalled()
  })

  it('触发确认弹窗、路由跳转和外部点击关闭菜单时均不向触发器抢焦', async () => {
    const { onDeploy, onRetry, router } = mount()

    // 1. 外部点击关闭菜单：焦点留在被点击的外部按钮
    const row1More = rowMore('失败堆栈一')
    row1More.focus()
    fireEvent.click(row1More)
    await screen.findByRole('menu')
    const outside = screen.getByRole('button', { name: '外部按钮' })
    fireEvent.mouseDown(outside)
    outside.focus()
    fireEvent.click(outside)
    await waitFor(() => expect(row1More.getAttribute('aria-expanded')).toBe('false'))
    expect(document.activeElement).toBe(outside)

    // 2. 菜单项触发确认弹窗：焦点进入弹窗，不被触发器抢回
    row1More.focus()
    fireEvent.click(row1More)
    const menuForConfirm = await screen.findByRole('menu')
    fireEvent.click(within(menuForConfirm).getByRole('menuitem', { name: '重试失败步骤' }))
    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByText('确认重试 失败堆栈一')).toBeTruthy()
    const okBtn = within(dialog).getByRole('button', { name: '确认重试' })
    okBtn.focus()
    await waitFor(() => expect(row1More.getAttribute('aria-expanded')).toBe('false'))
    expect(dialog.contains(document.activeElement)).toBe(true)
    fireEvent.click(okBtn)
    await waitFor(() => expect(onRetry).toHaveBeenCalledWith('r1'))

    // 3. 菜单项触发路由跳转：跳到目标页且焦点不丢失/不被旧触发器抢走
    const row2More = rowMore('失败堆栈二')
    row2More.focus()
    fireEvent.click(row2More)
    const menuForNav = await screen.findByRole('menu')
    fireEvent.click(within(menuForNav).getByRole('menuitem', { name: '部署选定版本' }))
    expect(await screen.findByText('已进入部署页')).toBeTruthy()
    expect(onDeploy).toHaveBeenCalledWith('r2')
    expect(router.state.location.pathname).toBe('/deploy/r2')
    expect(document.activeElement).toBe(screen.getByRole('button', { name: '目标页首按钮' }))
  })
})

it('写 to 的操作是链接：可见的和“更多”里的都能复制地址，点了在本页跳转', async () => {
  const router = createMemoryRouter(
    [
      {
        path: '*',
        element: (
          <RowActions
            max={2}
            actions={[
              { key: 'a', label: '告警历史', to: '/alerts?checkId=1' },
              { key: 'b', label: '编辑', onClick: () => {} },
              { key: 'c', label: '执行记录', to: '/runs' },
            ]}
          />
        ),
      },
    ],
    { initialEntries: ['/checks'] },
  )
  render(<RouterProvider router={router} />)
  const link = screen.getByRole('link', { name: '告警历史' })
  expect(link.getAttribute('href')).toBe('/alerts?checkId=1')
  fireEvent.click(screen.getByRole('button', { name: '更多' }))
  expect((await screen.findByRole('menuitem', { name: '执行记录' })).getAttribute('href')).toBe(
    '/runs',
  )
  fireEvent.click(link)
  await waitFor(() =>
    expect(router.state.location.pathname + router.state.location.search).toBe('/alerts?checkId=1'),
  )
})
