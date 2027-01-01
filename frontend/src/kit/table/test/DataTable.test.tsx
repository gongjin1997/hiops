import {
  cleanup,
  fireEvent,
  render as mount,
  screen,
  waitFor,
  within,
} from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { useState, type ComponentProps, type Key, type ReactElement } from 'react'
import { MemoryRouter } from '@/lib/router'
import { Button } from '@/kit'
import { msg } from '@/i18n'
import { DataTable, LOADED, Panel, type BatchAction, type Column } from '@/kit'
import { ApiError } from '@/lib/request/errors'
import { isActionColumn, resolveColumns } from '../columns'

interface Host {
  id: string
  name: string
  ip: string
  os: string
}

const render = (ui: ReactElement) => mount(ui, { wrapper: MemoryRouter })

const HOSTS: Host[] = [
  { id: 'h1', name: 'web-01', ip: '10.0.0.1', os: 'linux' },
  { id: 'h2', name: 'web-02', ip: '10.0.0.2', os: 'linux' },
]

const COLUMNS: Column<Host>[] = [
  { key: 'name', title: '主机名', dataIndex: 'name' },
  { key: 'ip', title: '地址', dataIndex: 'ip' },
  { key: 'os', title: '系统', dataIndex: 'os', defaultHidden: true },
]

const SEARCH = '搜索主机'

function Hosts({
  id,
  actions = [],
  onRefresh,
}: {
  id?: string
  actions?: BatchAction[]
  onRefresh?: () => void
}) {
  const [selected, setSelected] = useState<Key[]>([])
  return (
    <>
      <DataTable<Host>
        id={id}
        columns={COLUMNS}
        rowKey={(r) => r.id}
        data={HOSTS}
        query={LOADED}
        variant="inset"
        empty={{ title: '没有主机' }}
        toolbar={{
          search: { value: '', onChange: () => undefined, placeholder: SEARCH },
          onRefresh,
          actions: <Button>接入主机</Button>,
        }}
        selection={{ selected, onChange: setSelected, actions, unit: '台' }}
        ariaLabel="主机"
      />
    </>
  )
}

const header = (name: string) => screen.queryByRole('columnheader', { name })
const rowBox = (name: string) =>
  within(screen.getByRole('row', { name: new RegExp(name) })).getByRole('checkbox')
const allBox = () => document.querySelector('thead [role=checkbox]')

afterEach(() => {
  cleanup()
  window.localStorage.clear()
})

it('勾选后工具栏左边换成批量操作（危险的在最后），刷新留着；取消选择后搜索回来，焦点落在全选框', () => {
  const exportRows = vi.fn()
  const remove = vi.fn()
  const refresh = vi.fn()
  render(
    <Hosts
      onRefresh={refresh}
      actions={[
        { key: 'remove', label: '删除', danger: true, onClick: remove },
        { key: 'export', label: '导出', onClick: exportRows },
      ]}
    />,
  )
  expect(screen.getByPlaceholderText(SEARCH)).toBeTruthy()
  expect(screen.getByRole('button', { name: '接入主机' })).toBeTruthy()
  expect(screen.queryByRole('region', { name: msg.common.selectedAnnounce('1', '台') })).toBeNull()

  fireEvent.click(rowBox('web-01'))
  const toolbar = screen.getByRole('toolbar')
  const bar = within(toolbar).getByRole('region', { name: msg.common.selectedAnnounce('1', '台') })
  // 还是工具栏这一行：搜索和页面级操作让位，刷新留着，表格不往下挪
  expect(screen.getAllByRole('toolbar')).toHaveLength(1)
  expect(screen.queryByPlaceholderText(SEARCH)).toBeNull()
  expect(screen.queryByRole('button', { name: '接入主机' })).toBeNull()
  fireEvent.click(within(toolbar).getByRole('button', { name: msg.common.refresh }))
  expect(refresh).toHaveBeenCalledTimes(1)
  const buttons = within(bar)
    .getAllByRole('button')
    .map((b) => b.textContent)
  expect(buttons).toEqual([msg.common.clearSelection, '导出', '删除'])
  fireEvent.click(within(bar).getByRole('button', { name: '导出' }))
  expect(exportRows).toHaveBeenCalledTimes(1)

  fireEvent.click(within(bar).getByRole('button', { name: msg.common.clearSelection }))
  expect(screen.queryByRole('region', { name: msg.common.selectedAnnounce('1', '台') })).toBeNull()
  expect(screen.getByPlaceholderText(SEARCH)).toBeTruthy()
  expect(screen.getByRole('button', { name: '接入主机' })).toBeTruthy()
  expect(rowBox('web-01').getAttribute('aria-checked')).toBe('false')
  expect(document.activeElement).toBe(allBox())
  expect(remove).not.toHaveBeenCalled()
})

it('表格设置里的列：首列固定，次要列默认隐藏；隐藏和打开的选择按表格 id 存在本机', async () => {
  const view = render(<Hosts id="test.hosts" />)
  expect(header('地址')).toBeTruthy()
  expect(header('系统')).toBeNull()

  fireEvent.click(screen.getByRole('button', { name: msg.common.tableSettings }))
  const list = await screen.findByRole('list', { name: msg.common.columnSettings })
  expect(within(list).getByRole('checkbox', { name: '主机名' })).toHaveProperty('disabled', true)
  fireEvent.click(within(list).getByRole('checkbox', { name: '地址' }))
  fireEvent.click(within(list).getByRole('checkbox', { name: '系统' }))
  await waitFor(() => expect(header('地址')).toBeNull())
  expect(header('系统')).toBeTruthy()

  view.unmount()
  render(<Hosts id="test.hosts" />)
  expect(header('地址')).toBeNull()
  expect(header('系统')).toBeTruthy()
  expect(header('主机名')).toBeTruthy()
})

it('行高：三档是一组单选，当前一档是选中状态，并按表格 id 记住', async () => {
  const view = render(<Hosts id="test.density" />)
  fireEvent.click(screen.getByRole('button', { name: msg.common.tableSettings }))
  const group = await screen.findByRole('radiogroup', { name: msg.common.rowHeight })
  expect(within(group).getByRole('radio', { name: msg.common.densityStandard })).toHaveProperty(
    'checked',
    true,
  )
  fireEvent.click(within(group).getByRole('radio', { name: msg.common.densityCompact }))
  expect(within(group).getByRole('radio', { name: msg.common.densityCompact })).toHaveProperty(
    'checked',
    true,
  )
  view.unmount()

  render(<Hosts id="test.density" />)
  fireEvent.click(screen.getByRole('button', { name: msg.common.tableSettings }))
  const again = await screen.findByRole('radiogroup', { name: msg.common.rowHeight })
  expect(within(again).getByRole('radio', { name: msg.common.densityCompact })).toHaveProperty(
    'checked',
    true,
  )
  expect(within(again).getByRole('radio', { name: msg.common.densityStandard })).toHaveProperty(
    'checked',
    false,
  )
})

it('没有 id 的表格不出现表格设置', () => {
  render(<Hosts />)
  expect(screen.queryByRole('button', { name: msg.common.tableSettings })).toBeNull()
})

it('只有 ops、actions 是操作列；叫 action、op 的数据列照常排序、默认隐藏、能在列设置里调整', () => {
  const cols = [
    { key: 'name', title: '名称' },
    { key: 'action', title: '动作' },
    { key: 'op', title: '类型', defaultHidden: true },
    { key: 'ops', title: '操作' },
  ]
  const r = resolveColumns(cols, {})
  expect(r.ordered.map((c) => c.key)).toEqual(['name', 'action', 'op', 'ops'])
  expect(r.visible.map((c) => c.key)).toEqual(['name', 'action', 'ops'])
  expect(['action', 'op'].every(r.adjustable)).toBe(true)
  expect(r.adjustable('ops')).toBe(false)
  expect(isActionColumn({ key: 'actions' })).toBe(true)
  expect(isActionColumn({ key: 'action' })).toBe(false)
})

it('current 标出右边正在看的那一行，不算勾选', () => {
  const { container } = render(
    <DataTable<Host>
      columns={COLUMNS}
      rowKey={(r) => r.id}
      data={HOSTS}
      query={LOADED}
      current={(r) => r.id === HOSTS[1].id}
      empty={{ title: '没有主机' }}
    />,
  )
  const marked = container.querySelectorAll('tr[data-selected]')
  expect(marked).toHaveLength(1)
  expect(marked[0].getAttribute('aria-current')).toBe('true')
  expect(marked[0].getAttribute('data-row-key')).toBe(HOSTS[1].id)
})

it('height=auto 卡片内的 panel 与 bare 表格按内容展开不加 fill 塌陷类，默认 fill 表格保持填充', () => {
  const { container } = render(
    <>
      <DataTable<Host>
        noFoot
        columns={COLUMNS}
        rowKey={(r) => r.id}
        data={HOSTS}
        query={LOADED}
        empty={{ title: '没有主机' }}
        panel={{ height: 'auto', title: '自动高度面板表', 'aria-label': '自动高度面板表' }}
      />
      <Panel height="auto" padding="none" title="自动高度外层卡片" aria-label="自动高度外层卡片">
        <DataTable<Host>
          variant="bare"
          noFoot
          columns={COLUMNS}
          rowKey={(r) => r.id}
          data={HOSTS}
          query={LOADED}
          empty={{ title: '没有主机' }}
        />
      </Panel>
      <DataTable<Host>
        noFoot
        columns={COLUMNS}
        rowKey={(r) => r.id}
        data={HOSTS}
        query={LOADED}
        empty={{ title: '没有主机' }}
        panel={{ title: '默认填充面板表', 'aria-label': '默认填充面板表' }}
      />
    </>,
  )
  const frameOf = (el: HTMLElement) => el.querySelector('[data-table-frame]')!.className.split(' ')
  const autoPanel = screen.getByRole('region', { name: '自动高度面板表' })
  const autoBare = screen.getByRole('region', { name: '自动高度外层卡片' })
  const fillPanel = screen.getByRole('region', { name: '默认填充面板表' })
  for (const panel of [autoPanel, autoBare, fillPanel]) {
    expect(panel.classList.contains('overflow-hidden')).toBe(true)
    expect(panel.querySelector('[data-table-scroll]')?.classList.contains('overflow-auto')).toBe(
      true,
    )
  }
  expect(frameOf(autoPanel)).not.toContain('flex-1')
  expect(frameOf(autoBare)).not.toContain('flex-1')
  expect(frameOf(fillPanel)).toContain('flex-1')
  expect(container.querySelectorAll('[data-table-frame]')).toHaveLength(3)
})

it('variant=inset 空态表格采用紧凑 160px 最小高度，不随容器测量高度反复撑高', () => {
  const { container } = render(
    <>
      <DataTable<Host>
        variant="inset"
        noFoot
        columns={COLUMNS}
        rowKey={(r) => r.id}
        data={[]}
        query={LOADED}
        empty={{ title: '暂无登记记录' }}
        ariaLabel="内嵌空表"
      />
    </>,
  )
  expect(screen.getByText('暂无登记记录')).toBeTruthy()
  expect(container.querySelector('[data-block-state]')!.closest('.min-h-40')).not.toBeNull()
})

it('只有标题、没有工具栏的卡片表格：表格设置在卡片头里，不单独占一行', () => {
  const { container } = render(
    <>
      <DataTable<Host>
        id="t.head"
        panel={{ title: '版本分布' }}
        noFoot
        columns={COLUMNS}
        rowKey={(r) => r.id}
        data={HOSTS}
        query={LOADED}
        empty={{ title: '没有主机' }}
      />
    </>,
  )
  const head = container.querySelector<HTMLElement>('[data-panel] > header')!
  expect(within(head).getAllByRole('button')).toHaveLength(1)
  expect(container.querySelector('[data-panel-body]')!.querySelectorAll('button')).toHaveLength(0)
})

it('游标翻页：左边写本页条数；只有一页时就是全部，不摆翻页按钮', () => {
  const table = (hasNext: boolean) => (
    <>
      <DataTable<Host>
        columns={COLUMNS}
        rowKey={(r) => r.id}
        data={HOSTS}
        query={LOADED}
        empty={{ title: '没有主机' }}
        cursor={{ hasPrev: false, hasNext, onPrev: () => undefined, onNext: () => undefined }}
      />
    </>
  )
  const { rerender } = render(table(false))
  expect(screen.getByText('共 2 条')).toBeTruthy()
  expect(screen.queryByText(msg.common.nextPage)).toBeNull()
  rerender(table(true))
  expect(screen.getByText('本页 2 条')).toBeTruthy()
  expect(
    screen.getByRole<HTMLButtonElement>('button', { name: msg.common.prevPage }).disabled,
  ).toBe(true)
  expect(
    screen.getByRole<HTMLButtonElement>('button', { name: msg.common.nextPage }).disabled,
  ).toBe(false)
})

it('详情分栏按弹性列预留最小宽度，固定列和默认值不受影响', () => {
  const table = (width?: number) => (
    <DataTable<Host>
      columns={[...COLUMNS, { key: 'state', title: '状态', width: 96 }]}
      flexMinWidth={width}
      data={HOSTS}
      rowKey={(row) => row.id}
      variant="inset"
      query={LOADED}
      empty={{ title: '暂无主机' }}
    />
  )
  const { rerender } = render(table())
  const frame = screen.getByRole('table').closest('[data-table-frame="inset"]')
  expect(frame?.classList.contains('shrink-0')).toBe(true)
  expect(screen.getByRole('table').style.minWidth).toBe('416px')
  rerender(table(112))
  expect(screen.getByRole('table').style.minWidth).toBe('320px')
  expect(
    screen.getByRole('table').querySelector('col:last-child')?.getAttribute('style'),
  ).toContain('96px')
})

it('刷新失败时留着旧数据并写明；没有权限了就不再显示', () => {
  const retry = vi.fn()
  const table = (error: unknown) => (
    <DataTable<Host>
      columns={COLUMNS}
      rowKey={(r) => r.id}
      data={HOSTS}
      query={{ ...LOADED, error, refetch: retry }}
      total={2}
      empty={{ title: '没有主机' }}
    />
  )
  const view = render(table(new Error('网络不通')))
  expect(screen.getByText('web-01')).toBeTruthy()
  expect(screen.getByText(msg.common.staleRows)).toBeTruthy()
  fireEvent.click(screen.getByRole('button', { name: msg.common.retry }))
  expect(retry).toHaveBeenCalledOnce()

  view.rerender(table(new ApiError(403, '没有权限了')))
  expect(screen.queryByText('web-01')).toBeNull()
  expect(screen.queryByText(msg.common.total('2'))).toBeNull()
  expect(screen.getByText(/没有权限了/)).toBeTruthy()
})

const states = (props: Partial<ComponentProps<typeof DataTable<Host>>>) => (
  <DataTable<Host>
    columns={COLUMNS}
    rowKey={(r) => r.id}
    data={[]}
    query={LOADED}
    empty={{ title: '还没有主机' }}
    ariaLabel="主机"
    {...props}
  />
)
const CREATE = { label: '添加主机', onClick: vi.fn() }

it('新建一屏只有一个：一条都没有时在正文里，有内容、筛不到、出错时在工具栏里', () => {
  const place = () => {
    const button = screen.getByRole('button', { name: '添加主机' })
    expect(button.className).toContain('bg-primary')
    return button.closest('[data-block-state]') ? 'body' : 'toolbar'
  }
  const view = render(states({ toolbar: { create: CREATE } }))
  expect(place()).toBe('body')
  fireEvent.click(screen.getByRole('button', { name: '添加主机' }))
  expect(CREATE.onClick).toHaveBeenCalledOnce()
  view.rerender(states({ toolbar: { create: CREATE }, data: HOSTS }))
  expect(place()).toBe('toolbar')
  view.rerender(
    states({
      toolbar: { create: CREATE },
      query: { ...LOADED, data: undefined, error: new Error('x') },
    }),
  )
  expect(place()).toBe('toolbar')

  const clear = vi.fn()
  view.rerender(
    states({
      toolbar: { create: CREATE, filtered: true },
      noMatch: { title: '未找到匹配的主机', onClear: clear },
    }),
  )
  expect(place()).toBe('toolbar')
  fireEvent.click(screen.getByRole('button', { name: msg.common.clearFilters }))
  expect(clear).toHaveBeenCalledOnce()
})

it('从没读到过时，上层传空数组也按加载中或读取失败显示，不写“还没有”；留着的旧行照常显示', () => {
  const first = { ...LOADED, data: undefined }
  const view = render(states({ query: { ...first, isLoading: true, isFetching: true } }))
  expect(screen.queryByText('还没有主机')).toBeNull()
  view.rerender(states({ query: { ...first, error: new Error('x') } }))
  expect(screen.getByText(msg.common.errors.readFailed)).toBeTruthy()
  expect(screen.queryByText(msg.common.staleRows)).toBeNull()
  expect(screen.queryByText('还没有主机')).toBeNull()
  view.rerender(states({ data: HOSTS, query: { ...first, isLoading: true, isFetching: true } }))
  expect(screen.getByText('web-01')).toBeTruthy()
  view.rerender(states({ query: { ...LOADED, data: [] } }))
  expect(screen.getByText('还没有主机')).toBeTruthy()
})

it('一行都没有时没有全选框，也不写“共 0 条”', () => {
  const selection = { selected: [], onChange: vi.fn(), actions: [], unit: '台' }
  const view = render(states({ selection, total: 0 }))
  expect(allBox()).toBeNull()
  expect(screen.queryByText(msg.common.total('0'))).toBeNull()
  view.rerender(states({ selection, data: HOSTS, total: 2 }))
  expect(allBox()).toBeTruthy()
  expect(screen.getByText(msg.common.total('2'))).toBeTruthy()
})

it('可选列每一行都没有值时不占位置，有一行有值就显示', () => {
  const columns: Column<Host>[] = [
    COLUMNS[0],
    { key: 'note', title: '说明', optional: true, render: (_, r) => r.os || msg.common.empty },
  ]
  const none = HOSTS.map((h) => ({ ...h, os: '' }))
  const view = render(states({ columns, data: none }))
  expect(header('说明')).toBeNull()
  view.rerender(states({ columns, data: [none[0], HOSTS[1]] }))
  expect(header('说明')).toBeTruthy()
  // 还没有数据时照全列画表头
  view.rerender(states({ columns, data: [] }))
  expect(header('说明')).toBeTruthy()
})

it('整页新建保留链接，空表可以同时提供准备操作，禁用时不导航', () => {
  const create = { label: '新建工程', to: '/projects/new' }
  const empty = { title: '还没有工程', action: <Button variant="outline">准备环境</Button> }
  const view = render(states({ toolbar: { create }, empty }))
  const body = screen.getByText(empty.title).closest('[data-block-state]')!
  const link = () => screen.getByRole('link', { name: create.label })
  expect(link().getAttribute('href')).toBe(create.to)
  expect(body.contains(link())).toBe(true)
  expect(body.contains(screen.getByRole('button', { name: '准备环境' }))).toBe(true)
  view.rerender(states({ data: HOSTS, toolbar: { create }, empty }))
  expect(link().closest('[data-block-state]')).toBeNull()
  expect(screen.queryByText('准备环境')).toBeNull()
  view.rerender(states({ data: HOSTS, toolbar: { create: { ...create, disabled: true } }, empty }))
  expect(screen.queryByRole('link', { name: create.label })).toBeNull()
  expect(screen.getByRole('button', { name: create.label }).hasAttribute('disabled')).toBe(true)
})
