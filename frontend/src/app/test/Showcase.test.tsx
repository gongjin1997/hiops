// /console/components 组件总览：只给平台管理员；标志四档尺寸；每个输入都有名称；弹层能打开、关上以后焦点回来。
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { msg } from '@/i18n'
import { authKeys } from '@/lib/auth'
import { Component as Showcase } from '../showcase/routes'

vi.mock('@/domain/Chart/TimeSeriesImpl', () => ({
  default: ({ ariaLabel }: { ariaLabel: string }) => <div role="img" aria-label={ariaLabel} />,
}))

const T = msg.showcase

function mount(isAdmin = true) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  qc.setQueryData(authKeys.me, { user: { id: 'u1', name: '成员', isAdmin, subjectType: 'user' } })
  const router = createMemoryRouter([{ path: '/console/components', element: <Showcase /> }], {
    initialEntries: ['/console/components'],
  })
  return render(
    <QueryClientProvider client={qc}>
      <TestShell>
        <RouterProvider router={router} />
      </TestShell>
    </QueryClientProvider>,
  )
}

afterEach(() => {
  cleanup()
  vi.unstubAllEnvs()
})

describe('组件总览', () => {
  it('构建产物里非管理员看到无权访问，管理员照常看到', async () => {
    vi.stubEnv('DEV', false)
    mount(false)
    expect(screen.getByText(msg.shell.states.forbiddenBlockTitle)).toBeTruthy()
    expect(screen.queryByText(T.intro)).toBeNull()
    cleanup()
    mount(true)
    expect(screen.getByText(T.states.pageGuard)).toBeTruthy()
    expect(await screen.findByText(T.objects.arrowKeys)).toBeTruthy()
    expect(screen.getByText(msg.shell.states.forbiddenPageTitle)).toBeTruthy()
    expect(screen.getByText(T.intro)).toBeTruthy()
    expect(screen.getByText(msg.common.errors.requestFailed('146c2f8a'))).toBeTruthy()
  })

  it('主机列表从末项开始，搜索选中后清空筛选并显示全部', async () => {
    mount()
    const list = within(screen.getByRole('list', { name: T.hostList }))
    const rows = list.getAllByRole('button')
    expect(rows).toHaveLength(24)
    expect(rows.at(-1)?.textContent).toContain('web-24')
    expect(rows.at(-1)?.getAttribute('aria-current')).toBe('true')
    const note = screen.getByRole('textbox', { name: T.hostNote })
    expect(note.getAttribute('placeholder')).toBe('web-24')
    fireEvent.change(note, { target: { value: 'one' } })
    const search = screen.getByPlaceholderText(T.hostSearch)
    fireEvent.change(search, { target: { value: 'WEB-01' } })
    await waitFor(() => expect(list.getAllByRole('button')).toHaveLength(1))
    fireEvent.click(list.getByRole('button', { name: /web-01/ }))
    await waitFor(() => expect((search as HTMLInputElement).value).toBe(''))
    const all = list.getAllByRole('button')
    expect(all).toHaveLength(rows.length)
    expect(all[0].getAttribute('aria-current')).toBe('true')
    expect((screen.getByPlaceholderText('web-01') as HTMLInputElement).value).toBe('')
    expect(all.at(-1)?.hasAttribute('aria-current')).toBe(false)
  })

  it('操作行能查看完整原因，退出后仍可执行右侧操作', async () => {
    mount()
    const trigger = screen.getByRole('button', { name: T.panelReason })
    const footer = within(trigger.closest('footer')!)
    const shorter = footer.getByRole('button', { name: T.showBriefReason })
    const hide = footer.getByRole('button', { name: T.hideReason })
    expect(shorter.parentElement).toBe(hide.parentElement)
    expect(shorter.parentElement?.contains(trigger)).toBe(false)
    expect(trigger.title).toBe(T.panelReason)
    trigger.focus()
    fireEvent.click(trigger)
    const detail = await screen.findByRole('dialog', { name: msg.common.detail })
    expect(detail.textContent).toBe(T.panelReason)
    fireEvent.keyDown(detail, { key: 'Escape' })
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    await waitFor(() => expect(document.activeElement).toBe(trigger))
    fireEvent.click(shorter)
    expect(footer.getByRole('button', { name: T.briefReason })).toBeTruthy()
    fireEvent.click(footer.getByRole('button', { name: T.showFullReason }))
    fireEvent.click(hide)
    expect(shorter.hasAttribute('disabled')).toBe(true)
    expect(screen.queryByRole('button', { name: T.panelReason })).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: T.showReason }))
    expect(screen.getByRole('button', { name: T.panelReason })).toBeTruthy()
  })

  it('分区示例能切换当前项并只给连接显示状态', async () => {
    mount()
    const nav = within(screen.getByRole('navigation', { name: T.sections.navigation }))
    const tabs = msg.admin.integrations.tabs
    expect(nav.getByRole('link', { name: tabs.security }).getAttribute('aria-current')).toBe('page')
    fireEvent.click(nav.getByRole('link', { name: tabs.registry }))
    await waitFor(() =>
      expect(nav.getByRole('link', { name: tabs.registry }).getAttribute('aria-current')).toBe(
        'page',
      ),
    )
    fireEvent.click(screen.getByLabelText(T.connectionStatus))
    expect(nav.getAllByRole('img', { name: T.tones.success })).toHaveLength(4)
    expect(nav.getByRole('link', { name: tabs.security }).querySelector('[role=img]')).toBeNull()
  })

  it('失败提示点名称可以查看对应目标', async () => {
    mount()
    fireEvent.click(await screen.findByRole('button', { name: /查看 web-02/ }))
    expect(screen.getByText('web-02', { selector: '[role=status]' })).toBeTruthy()
    await screen.findByRole('img', { name: T.charts.cpu })
    await screen.findByRole('img', { name: T.charts.calls })
  })

  it('标志有四档尺寸，每个输入都有名称，没有空链接', () => {
    const { container } = mount()
    expect(
      [16, 24, 32, 48].map((n) =>
        screen.getByRole('img', { name: `${T.logoTitle} ${n}` }).getAttribute('width'),
      ),
    ).toEqual(['16', '24', '32', '48'])
    const nameless = [
      ...container.querySelectorAll<HTMLElement>('input:not([type="hidden"]), textarea'),
    ].filter(
      (el) =>
        !el.getAttribute('aria-label') &&
        !el.getAttribute('aria-labelledby') &&
        !el.closest('label') &&
        !(el.id && container.querySelector(`label[for="${CSS.escape(el.id)}"]`)),
    )
    expect(nameless.map((el) => el.outerHTML)).toEqual([])
    expect(container.querySelectorAll('a[href="#"]')).toHaveLength(0)
  })

  it('危险确认框默认聚焦在取消，按 Esc 关上以后焦点回到按钮', async () => {
    mount()
    const open = screen.getByRole('button', { name: T.overlay.confirm })
    open.focus()
    fireEvent.click(open)
    const box = await screen.findByRole('dialog')
    await waitFor(() =>
      expect(document.activeElement).toBe(
        within(box).getByRole('button', { name: msg.common.cancel }),
      ),
    )
    fireEvent.keyDown(document.activeElement!, { key: 'Escape' })
    await waitFor(() => expect(document.activeElement).toBe(open))
    expect(screen.queryByRole('dialog')).toBeNull()
  })
})

it('仅剩退役时直接显示，平时灰色、悬停才变红，其他行将退役收进更多', () => {
  const { container } = mount()
  const table = within(container.querySelector<HTMLElement>('[data-table-frame="bare"]')!)
  const failed = within(table.getByRole('row', { name: /web-04/ }))
  const retire = failed.getByRole('button', { name: T.table.retire })
  expect(retire.classList.contains('text-destructive')).toBe(false)
  expect(retire.className).toContain('hover:text-destructive')
  const normal = within(table.getByRole('row', { name: /web-01/ }))
  expect(normal.queryByRole('button', { name: T.table.retire })).toBeNull()
  expect(normal.getByRole('button', { name: msg.common.more })).toBeTruthy()
})

it('姓名链接只读一次全名，头像的姓氏仍可见', () => {
  mount()
  const link = screen.getByRole('link', { name: '成员' })
  expect(within(link).getByText('成')).toBeTruthy()
  expect(link.getAttribute('href')).toBe('/account/profile')
})

it('内嵌表格示例保留表头和全部目标行', () => {
  mount()
  const inset = screen.getByRole('table', { name: T.sections.inset })
  expect(within(inset).getAllByRole('row')).toHaveLength(3)
  fireEvent.click(within(inset).getByRole('button', { name: /展开详情 · web-01/ }))
  expect(within(inset).getByText(T.table.updated)).toBeTruthy()
  fireEvent.click(within(inset).getByRole('button', { name: /收起详情 · web-01/ }))
  expect(within(inset).queryByText(T.table.updated)).toBeNull()
})

it('演示刷新时只在表体显示进度，表行和外部操作仍在原处', () => {
  const { container } = mount()
  const trigger = screen.getByRole('switch', { name: T.table.refreshDemo })
  const table = container.querySelector('[data-table-frame="bare"]')!
  expect(table.closest('[data-panel]')?.classList.contains('overflow-hidden')).toBe(true)
  const row = table.querySelector('tr[data-row-key]')!
  expect(row).toBeTruthy()
  expect(table.querySelector('[role=progressbar]')).toBeNull()
  fireEvent.click(trigger)
  expect(table.querySelector('[role=progressbar]')?.getAttribute('aria-label')).toBe(
    msg.common.loading,
  )
  expect(row.closest('[aria-busy="true"]')).toBeTruthy()
  expect(table.querySelector('tr[data-row-key]')).toBe(row)
  fireEvent.click(trigger)
  expect(table.querySelector('[role=progressbar]')).toBeNull()
  expect(row.closest('[aria-busy="true"]')).toBeNull()
  const first = row.getAttribute('data-row-key')
  const panel = within(table as HTMLElement)
  fireEvent.click(panel.getByRole('button', { name: msg.common.nextPage }))
  expect(table.querySelector('tr[data-row-key]')?.getAttribute('data-row-key')).not.toBe(first)
  fireEvent.click(panel.getByRole('button', { name: msg.common.prevPage }))
  expect(table.querySelector('tr[data-row-key]')?.getAttribute('data-row-key')).toBe(first)
})

it('编辑记录保存后关闭，再次打开显示已保存的值', async () => {
  mount()
  const open = screen.getByRole('button', { name: T.objects.editor })
  fireEvent.click(open)
  const editor = within(await screen.findByRole('dialog', { name: T.objects.editor }))
  fireEvent.change(editor.getByRole('textbox', { name: T.objects.name }), {
    target: { value: '已保存的工程' },
  })
  fireEvent.click(editor.getByRole('button', { name: msg.common.save }))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  fireEvent.click(open)
  expect(await screen.findByDisplayValue('已保存的工程')).toBeTruthy()
})

it('抽屉记录用户输入，继续编辑保留草稿，确认放弃后重新打开为空', async () => {
  mount()
  const open = screen.getByRole('button', { name: T.overlay.drawer })
  fireEvent.click(open)
  const box = within(await screen.findByRole('dialog'))
  const save = box.getByRole('button', { name: msg.common.save }) as HTMLButtonElement
  expect(save.disabled).toBe(true)
  expect(box.getByText(T.overlay.draftHelp)).toBeTruthy()
  const name = box.getByRole('textbox', { name: T.fields.name })
  fireEvent.change(name, { target: { value: '   ' } })
  expect(save.disabled).toBe(true)
  fireEvent.change(name, { target: { value: '保留工程' } })
  expect(save.disabled).toBe(false)
  fireEvent.click(box.getByRole('button', { name: msg.common.cancel }))
  const keep = await screen.findByRole('button', { name: msg.common.continueEditing })
  await waitFor(() => expect(document.activeElement).toBe(keep))
  fireEvent.click(keep)
  await waitFor(() => expect(screen.queryByText(msg.common.leaveTitle)).toBeNull())
  expect(box.getByDisplayValue('保留工程')).toBe(name)
  fireEvent.click(box.getByRole('button', { name: msg.common.cancel }))
  fireEvent.click(await screen.findByRole('button', { name: msg.common.leave }))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  fireEvent.click(open)
  const fresh = within(await screen.findByRole('dialog'))
  expect(fresh.queryByDisplayValue('保留工程')).toBeNull()
  fireEvent.click(fresh.getByRole('button', { name: msg.common.cancel }))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
})

it('抽屉里的列表从首页打开，翻页只更新表体，关闭后重开回到首页', async () => {
  mount()
  const open = screen.getByRole('button', { name: T.overlay.tableDrawer })
  fireEvent.click(open)
  const dialog = await screen.findByRole('dialog', { name: T.overlay.tableDrawer })
  const controls = within(dialog)
  const frame = dialog.querySelector('[data-table-frame="drawer"]')!
  const scroll = frame.querySelector('[data-table-scroll]')!
  const footer = frame.querySelector('[data-table-foot]')!
  expect(scroll.contains(footer)).toBe(false)
  const first = scroll.querySelector('tr[data-row-key]')!.getAttribute('data-row-key')
  fireEvent.click(controls.getByRole('button', { name: msg.common.nextPage }))
  expect(scroll.querySelector('tr[data-row-key]')!.getAttribute('data-row-key')).not.toBe(first)
  fireEvent.click(controls.getByRole('button', { name: msg.common.closeWindow }))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  fireEvent.click(open)
  const again = await screen.findByRole('dialog', { name: T.overlay.tableDrawer })
  expect(again.querySelector('tr[data-row-key]')!.getAttribute('data-row-key')).toBe(first)
})
