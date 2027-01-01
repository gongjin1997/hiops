// 手机布局（DESIGN.md「窄屏与手机」）：底座按视口宽度改排，业务页面不用各自判断。
import { act, cleanup, fireEvent, render as mount, screen, within } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { Button, Input } from '@/kit'
import { msg } from '@/i18n'
import { MemoryRouter } from '@/lib/router'
import {
  DataTable,
  DescriptionList,
  LOADED,
  SectionNav,
  RowActions,
  rowExpansion,
  Segmented,
  SideList,
  SplitPanel,
  type Column,
} from '@/kit'
import { Toolbar } from '@/kit'
import { PHONE_QUERY, usePhone, useViewportMarks } from '@/lib/compat/useMedia'

const render = (ui: React.ReactElement) => mount(ui, { wrapper: MemoryRouter })

let phone = true
function stubMedia() {
  vi.stubGlobal('matchMedia', (query: string) => ({
    // 手机断点和“整页滚动”都按 max-width 767 判断
    matches: phone && query.includes('max-width: 767px'),
    media: query,
    onchange: null,
    addListener: () => {},
    removeListener: () => {},
    addEventListener: () => {},
    removeEventListener: () => {},
    dispatchEvent: () => false,
  }))
}

beforeEach(() => {
  phone = true
  stubMedia()
})
afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

function Probe() {
  return <span>{usePhone() ? 'phone' : 'desk'}</span>
}

it('usePhone 跟着视口断点走', () => {
  expect(PHONE_QUERY).toBe('(max-width: 767px)')
  render(<Probe />)
  expect(screen.getByText('phone')).toBeTruthy()
  cleanup()
  phone = false
  render(<Probe />)
  expect(screen.getByText('desk')).toBeTruthy()
})

function Marks() {
  useViewportMarks()
  return null
}

it('视口档位挂到 <html> 上供业务样式用：手机两个标记都有，桌面都没有，卸载后清掉', () => {
  const root = document.documentElement
  const view = render(<Marks />)
  expect(root.hasAttribute('data-hi-flow')).toBe(true)
  expect(root.hasAttribute('data-hi-phone')).toBe(true)
  view.unmount()
  expect(root.hasAttribute('data-hi-flow')).toBe(false)
  expect(root.hasAttribute('data-hi-phone')).toBe(false)
  phone = false
  render(<Marks />)
  expect(root.hasAttribute('data-hi-flow')).toBe(false)
  expect(root.hasAttribute('data-hi-phone')).toBe(false)
})

it('分栏卡片在手机上按侧栏、主栏的顺序上下排，不显示拖动线', () => {
  const view = render(
    <SplitPanel side={<div>侧栏</div>}>
      <div>主栏</div>
    </SplitPanel>,
  )
  const panes = [...view.container.querySelectorAll('[data-split-pane]')].map((el) =>
    el.getAttribute('data-split-pane'),
  )
  expect(panes).toEqual(['side', 'main'])
  expect(screen.queryByRole('separator')).toBeNull()
})

it.each([undefined, '工程步骤'])('跨过手机断点保留分栏中的编辑内容，折叠标题为 %s', (label) => {
  const media = Object.assign(new EventTarget(), { matches: false })
  vi.stubGlobal('matchMedia', () => media)
  render(
    <SplitPanel side={<Input aria-label="过滤" />} phoneSideLabel={label}>
      <Input aria-label="端口" />
    </SplitPanel>,
  )
  const port = screen.getByLabelText('端口')
  fireEvent.change(port, { target: { value: '8081' } })
  fireEvent.change(screen.getByLabelText('过滤'), { target: { value: 'api' } })
  for (const matches of [true, false]) {
    act(() => {
      media.matches = matches
      media.dispatchEvent(new Event('change'))
    })
    expect(!!screen.queryByRole('separator')).toBe(!matches)
    if (label && matches) fireEvent.click(screen.getByRole('button', { name: label }))
    expect(screen.getByLabelText('端口')).toBe(port)
    expect((port as HTMLInputElement).value).toBe('8081')
    expect((screen.getByLabelText('过滤') as HTMLInputElement).value).toBe('api')
  }
})

it('工具栏在手机上：一行搜索框和“筛选”，筛选条件都在从底部升起的面板里，页面级操作放到底部操作栏', async () => {
  const kind = vi.fn()
  render(
    <>
      <Toolbar
        search={{ value: '', onChange: () => undefined, placeholder: '搜索主机' }}
        filters={[
          {
            key: 'status',
            label: '状态',
            value: 'a',
            onChange: () => undefined,
            options: [{ value: 'a', label: '甲' }],
          },
          {
            key: 'kind',
            label: '类型',
            value: undefined,
            onChange: kind,
            options: [{ value: 'b', label: '乙' }],
          },
        ]}
        onRefresh={() => undefined}
        actions={<Button>新建</Button>}
      />
    </>,
  )
  expect(screen.getByPlaceholderText('搜索主机')).toBeTruthy()
  expect(screen.queryByRole('combobox', { name: '状态' })).toBeNull()
  // 已选一项：按钮上标 1
  const open = screen.getByRole('button', { name: new RegExp(msg.common.filter) })
  expect(open.textContent).toContain('1')
  // 页面级操作在 body 下的底部操作栏里，<html> 挂上标记给内容区留出高度
  const bar = screen.getByRole('group', { name: msg.common.pageActions })
  expect(bar.parentElement).toBe(document.body)
  expect(within(bar).getByRole('button', { name: '新建' })).toBeTruthy()
  expect(document.documentElement.hasAttribute('data-actionbar')).toBe(true)
  fireEvent.click(open)
  const sheet = await screen.findByRole('dialog')
  expect(within(sheet).getByRole('combobox', { name: '状态' })).toBeTruthy()
  expect(within(sheet).getByRole('combobox', { name: '类型' })).toBeTruthy()
  // 面板里先选好，点“查询”才生效并收起
  expect(within(sheet).getByRole('button', { name: msg.common.query })).toBeTruthy()
  expect(within(sheet).getByRole('button', { name: msg.common.reset })).toBeTruthy()
  expect(kind).not.toHaveBeenCalled()
  cleanup()
  expect(document.documentElement.hasAttribute('data-actionbar')).toBe(false)
})

it('一页只有一条底部操作栏：先挂上的工具栏占用，后来的把操作排在自己那一行；inset 表格的工具栏不占', () => {
  render(
    <>
      <Toolbar actions={<button type="button">新建主机</button>} />
      <Toolbar actions={<button type="button">添加成员</button>} />
      <Toolbar inset actions={<button type="button">添加一行</button>} />
    </>,
  )
  const bar = screen.getByRole('group', { name: msg.common.pageActions })
  expect(within(bar).getByRole('button', { name: '新建主机' })).toBeTruthy()
  expect(within(bar).queryByRole('button', { name: '添加成员' })).toBeNull()
  expect(screen.getByRole('button', { name: '添加成员' }).closest('[role=toolbar]')).not.toBeNull()
  expect(screen.getByRole('button', { name: '添加一行' }).closest('[role=toolbar]')).not.toBeNull()
})

interface Row {
  id: string
  name: string
  ip: string
}
interface Wide {
  id: string
  name: string
  a: string
  b: string
  c: string
  d: string
  e: string
}
const COLUMNS: Column<Row>[] = [
  { key: 'name', title: '主机名', dataIndex: 'name' },
  { key: 'ip', title: '地址', dataIndex: 'ip' },
]

it('表格在手机上换成卡片：名称在上，各项“列名 值”，操作在卡片下面，项多时收起，分页用简洁样式', () => {
  const open = vi.fn()
  const columns: Column<Wide>[] = [
    { key: 'name', title: '主机名', dataIndex: 'name' },
    ...['a', 'b', 'c', 'd', 'e'].map((k) => ({ key: k, title: `列${k}`, dataIndex: k })),
    { key: 'ops', title: '操作', render: () => <button type="button">编辑</button> },
  ]
  render(
    <DataTable<Wide>
      columns={columns}
      rowKey={(r) => r.id}
      data={[{ id: '1', name: 'web-01', a: '甲', b: '乙', c: '丙', d: '丁', e: '戊' }]}
      query={LOADED}
      empty={{ title: '没有主机' }}
      total={100}
      page={1}
      pageSize={20}
      onPageChange={() => undefined}
      onRow={() => ({ onClick: open })}
    />,
  )
  expect(screen.queryByRole('table')).toBeNull()
  const card = screen.getByText('web-01').closest('li') as HTMLElement
  expect(within(card).getByText('web-01')).toBeTruthy()
  expect(within(card).getByText('列a')).toBeTruthy()
  expect(within(card).getByText('丙')).toBeTruthy()
  // 后两项收起，点“另有 2 项”展开
  expect(within(card).queryByText('戊')).toBeNull()
  fireEvent.click(within(card).getByRole('button', { name: new RegExp(msg.common.moreFields(2)) }))
  expect(within(card).getByText('戊')).toBeTruthy()
  // 操作在卡片里，点操作不触发整卡点击
  fireEvent.click(within(card).getByRole('button', { name: '编辑' }))
  expect(open).not.toHaveBeenCalled()
  fireEvent.click(within(card).getByText('web-01'))
  expect(open).toHaveBeenCalledTimes(1)
  expect(screen.getByText('1 / 5')).toBeTruthy()
  cleanup()
  phone = false
  render(
    <DataTable<Row>
      columns={COLUMNS}
      rowKey={(r) => r.id}
      data={[{ id: '1', name: 'web-01', ip: '10.0.0.1' }]}
      query={LOADED}
      empty={{ title: '没有主机' }}
      total={100}
      page={1}
      pageSize={20}
      onPageChange={() => undefined}
    />,
  )
  expect(screen.getByRole('table')).toBeTruthy()
  expect(screen.queryByText('1 / 5')).toBeNull()
})

it('手机卡片能勾选：全选本页和单张卡的勾选都走表格的 selection', () => {
  const onChange = vi.fn()
  render(
    <DataTable<Row>
      columns={COLUMNS}
      rowKey={(r) => r.id}
      data={[
        { id: '1', name: 'web-01', ip: '10.0.0.1' },
        { id: '2', name: 'web-02', ip: '10.0.0.2' },
      ]}
      query={LOADED}
      empty={{ title: '没有主机' }}
      selection={{ selected: ['1'], onChange, actions: [] }}
    />,
  )
  const boxes = screen.getAllByRole('checkbox', { name: msg.common.selectRow })
  expect(boxes).toHaveLength(2)
  fireEvent.click(boxes[1])
  expect(onChange).toHaveBeenLastCalledWith(['1', '2'])
  fireEvent.click(screen.getByRole('checkbox', { name: msg.common.selectPage }))
  expect(onChange).toHaveBeenLastCalledWith(['1', '2'])
})

it('分区导航在手机上是横向一行链接：选中项带 aria-current，组之间有分隔', () => {
  const groups = [
    {
      items: [
        { key: 'a', label: '概览', to: '/x/a' },
        { key: 'b', label: '成员', to: '/x/b' },
      ],
    },
    { title: '资源', items: [{ key: 'c', label: '应用', to: '/x/c' }] },
  ]
  const view = render(<SectionNav label="对象分区" active="b" groups={groups} />)
  const nav = screen.getByRole('navigation', { name: '对象分区' })
  const links = screen.getAllByRole('link')
  expect(links.map((a) => a.getAttribute('href'))).toEqual(['/x/a', '/x/b', '/x/c'])
  expect(screen.getByRole('link', { name: /成员/ }).getAttribute('aria-current')).toBe('page')
  expect(nav.querySelectorAll('[aria-hidden]').length).toBe(1)
  view.unmount()
  phone = false
  render(<SectionNav label="对象分区" active="b" groups={groups} />)
  // 桌面上是竖排，组名写出来
  expect(screen.getByText('资源')).toBeTruthy()
})

it('异步补齐分区和状态点后选中项仍可见，普通刷新保留手动滚动位置', () => {
  const all: (() => void)[] = []
  const resize = () => all.forEach((run) => run())
  const disconnect = vi.fn()
  vi.stubGlobal(
    'ResizeObserver',
    class {
      constructor(cb: () => void) {
        all.push(cb)
      }
      observe() {}
      disconnect = disconnect
    },
  )
  const sample = (added: boolean) => (
    <SectionNav
      label="连接"
      active="security"
      groups={[
        {
          items: [
            { key: 'storage', label: '对象存储', to: '/storage' },
            ...(added ? [{ key: 'notify', label: '通知渠道', to: '/notify' }] : []),
            { key: 'security', label: '安全策略', to: '/security' },
          ],
        },
      ]}
    />
  )
  const view = render(sample(false))
  const nav = screen.getByRole('navigation', { name: '连接' })
  const active = screen.getByRole('link', { name: '安全策略' })
  let left = 310
  let width = 300
  Object.defineProperty(nav, 'clientWidth', { get: () => width })
  Object.defineProperties(active, {
    offsetWidth: { value: 90 },
    offsetLeft: { get: () => left },
  })
  view.rerender(sample(true))
  expect(nav.scrollLeft).toBe(205)
  left += 64
  resize()
  expect(nav.scrollLeft).toBe(269)
  width = 260
  resize()
  expect(nav.scrollLeft).toBe(289)
  nav.scrollLeft = 33
  view.rerender(sample(true))
  resize()
  expect(nav.scrollLeft).toBe(33)
  view.unmount()
  expect(disconnect).toHaveBeenCalled()
})

it('描述列表在手机上一律一列、标签在左', () => {
  const items = ['甲', '乙', '丙', '丁'].map((k) => ({ label: k, value: k + '值' }))
  const grid = () => document.querySelector('dl')!.className
  const view = render(<DescriptionList columns={4} items={items} />)
  expect(grid()).not.toMatch(/grid-cols-[2-4]/)
  // 标签和值在同一行
  expect(screen.getByText('甲').parentElement!.className).toContain('flex')
  view.unmount()
  phone = false
  render(<DescriptionList columns={4} items={items} />)
  expect(grid()).toMatch(/grid-cols-[2-4]/)
  expect(screen.getByText('甲').parentElement!.className).not.toContain('flex')
})

it('侧栏列表在手机上收成一行选择器，点开从底部选，选完收回', async () => {
  const onSelect = vi.fn()
  render(
    <SideList
      label="标签"
      groups={[
        {
          items: [
            { key: 'all', label: '全部标签', count: 13 },
            { key: 'db', label: '数据库连接', count: 5 },
          ],
        },
      ]}
      selected="all"
      onSelect={onSelect}
    />,
  )
  const picker = screen.getByRole('button', { name: /标签.*全部标签/ })
  expect(screen.queryByRole('button', { name: /数据库连接/ })).toBeNull()
  fireEvent.click(picker)
  const sheet = await screen.findByRole('dialog')
  fireEvent.click(within(sheet).getByRole('button', { name: /数据库连接/ }))
  expect(onSelect).toHaveBeenCalledWith('db')
})

it('分栏写了 phoneSideLabel 时，手机上侧栏默认收起成一行，点开再看', () => {
  render(
    <SplitPanel side={<div>目录树</div>} phoneSideLabel="主机分组">
      <div>主栏</div>
    </SplitPanel>,
  )
  const toggle = screen.getByRole('button', { name: '主机分组' })
  expect(toggle.getAttribute('aria-expanded')).toBe('false')
  expect(screen.getByText('目录树').closest('[hidden]')).not.toBeNull()
  fireEvent.click(toggle)
  expect(screen.getByText('目录树').closest('[hidden]')).toBeNull()
})

it('手机上展开步骤时从当前步骤看起', () => {
  render(
    <SplitPanel side={<a aria-current="step">部署</a>} phoneSideLabel="工程步骤">
      <div>主栏</div>
    </SplitPanel>,
  )
  const step = screen.getByText('部署')
  const pane = step.closest<HTMLElement>('[data-split-pane]')!
  step.getBoundingClientRect = () => new DOMRect(0, 500, 300, 36)
  pane.getBoundingClientRect = () => new DOMRect(0, 140, 300, 400)
  expect(pane.scrollTop).toBe(0)
  fireEvent.click(screen.getByRole('button', { name: '工程步骤' }))
  expect(pane.scrollTop).toBe(352)
})

it('侧栏本地搜索未命中当前项时，只过滤抽屉，手机标题仍是当前项和它的计数', async () => {
  const onSelect = vi.fn()
  render(
    <SideList
      label="标签"
      groups={[
        {
          items: [
            { key: 'all', label: '全部标签', count: 13 },
            { key: 'db', label: '数据库连接', count: 5 },
          ],
        },
      ]}
      search={{
        value: '数据库',
        onChange: vi.fn(),
        placeholder: '搜索标签',
        filter: (item) => item.key === 'db',
      }}
      selected="all"
      onSelect={onSelect}
    />,
  )
  const picker = screen.getByRole('button', { name: /标签.*全部标签.*13/ })
  fireEvent.click(picker)
  const sheet = within(await screen.findByRole('dialog'))
  expect(sheet.queryByText('全部标签')).toBeNull()
  expect(sheet.getByRole('button', { name: /数据库连接.*5/ })).toBeTruthy()
  expect(picker.textContent).toContain('全部标签13')
  expect(onSelect).not.toHaveBeenCalled()
})

it('手机长侧栏只滚动列表，搜索和新建都在滚动区外', async () => {
  const items = Array.from({ length: 60 }, (_, i) => ({ key: String(i), label: '分组' + i }))
  render(
    <SideList
      label="标签"
      groups={[{ items }]}
      selected="59"
      onSelect={vi.fn()}
      search={{ value: '', onChange: vi.fn(), placeholder: '搜索标签' }}
      create={{ label: '新建标签', onClick: vi.fn() }}
    />,
  )
  fireEvent.click(screen.getByRole('button', { name: /标签.*分组59/ }))
  const dialog = await screen.findByRole('dialog')
  const sheet = within(dialog)
  const scroll = sheet.getByRole('list').closest('.overflow-auto')
  const body = scroll?.closest('.overflow-hidden')
  expect(body?.classList.contains('flex')).toBe(true)
  expect(body?.classList.contains('flex-col')).toBe(true)
  expect(scroll?.contains(sheet.getByText('分组59'))).toBe(true)
  for (const control of [
    sheet.getByRole('searchbox'),
    sheet.getByRole('button', { name: '新建标签' }),
  ]) {
    expect(body?.contains(control)).toBe(true)
    expect(scroll?.contains(control)).toBe(false)
  }
})

it.each([
  { mobile: true, paged: false },
  { mobile: true, paged: true },
  { mobile: false, paged: false },
  { mobile: false, paged: true },
])('手动翻页回到表头，后台刷新保留位置（手机 $mobile，页码 $paged）', ({ mobile, paged }) => {
  phone = mobile
  const newer = vi.fn()
  const older = vi.fn()
  const change = vi.fn()
  const table = (fetching = false) => (
    <DataTable<Row>
      columns={COLUMNS}
      rowKey={(r) => r.id}
      data={[{ id: '1', name: 'web-01', ip: '10.0.0.1' }]}
      query={{ ...LOADED, isFetching: fetching }}
      empty={{ title: '没有主机' }}
      total={61}
      pageSize={20}
      page={2}
      onPageChange={paged ? change : undefined}
      cursor={paged ? undefined : { hasNext: true, hasPrev: true, onNext: older, onPrev: newer }}
    />
  )
  const view = render(table())
  const body = view.container.querySelector<HTMLElement>('[data-table-scroll]')!
  const reset = vi.fn()
  const reveal = vi.fn()
  body.scrollTo = reset
  body.scrollIntoView = reveal
  view.rerender(table(true))
  view.rerender(table())
  expect(reset).not.toHaveBeenCalled()
  expect(reveal).not.toHaveBeenCalled()
  for (const name of [msg.common.nextPage, msg.common.prevPage]) {
    fireEvent.click(screen.getByRole('button', { name }))
  }
  if (paged) {
    expect(change.mock.calls).toEqual([
      [3, 20],
      [1, 20],
    ])
  } else {
    expect(older).toHaveBeenCalledTimes(1)
    expect(newer).toHaveBeenCalledTimes(1)
  }
  expect(reset).toHaveBeenCalledTimes(2)
  expect(reset).toHaveBeenLastCalledWith({ top: 0 })
  expect(reveal).toHaveBeenCalledTimes(mobile ? 2 : 0)
  if (mobile) expect(reveal).toHaveBeenLastCalledWith({ block: 'start', inline: 'nearest' })
})

const VIEWS = [
  { value: 'table', icon: <i />, iconOnly: true, label: '表格视图' },
  { value: 'hex', icon: <i />, iconOnly: true, label: '蜂窝视图' },
]

it('两个图标二选一：手机上只放换过去的那一个，电脑上是一组单选', () => {
  const change = vi.fn()
  const view = render(
    <Segmented value="table" onChange={change} options={VIEWS} aria-label="视图" />,
  )
  fireEvent.click(screen.getByRole('button', { name: '蜂窝视图' }))
  expect(change).toHaveBeenCalledWith('hex')
  expect(screen.queryByRole('radio')).toBeNull()
  view.unmount()
  phone = false
  render(<Segmented value="table" onChange={change} options={VIEWS} aria-label="视图" />)
  expect(screen.getAllByRole('radio')).toHaveLength(2)
})

it('工具栏里只有刷新时手机上不单独占一行，刷新跟着表格的合计走', () => {
  const refresh = vi.fn()
  render(
    <DataTable<Row>
      columns={COLUMNS}
      rowKey={(r) => r.id}
      data={[{ id: '1', name: 'web-01', ip: '10.0.0.1' }]}
      query={LOADED}
      empty={{ title: '没有主机' }}
      toolbar={{ onRefresh: refresh }}
    />,
  )
  expect(screen.queryByRole('toolbar')).toBeNull()
  const button = screen.getByRole('button', { name: msg.common.refresh })
  expect(button.closest('[data-table-foot]')).toBeTruthy()
  fireEvent.click(button)
  expect(refresh).toHaveBeenCalledOnce()
})

it('筛选面板里名称写在上面，框里没选时写“不限”', async () => {
  render(
    <Toolbar
      filters={[{ key: 'state', label: '状态', value: undefined, onChange: vi.fn(), options: [] }]}
    />,
  )
  fireEvent.click(screen.getByRole('button', { name: msg.common.filter }))
  const panel = within(await screen.findByRole('dialog'))
  expect(panel.getByText('状态')).toBeTruthy()
  expect(panel.getByText(msg.common.anyValue)).toBeTruthy()
})

it.each(['重试', '展开详情'])('手机内嵌卡片把%s放在末项右侧，点击范围不越出行边界', (action) => {
  const expand = action === '展开详情'
  const columns: Column<Row>[] = [
    COLUMNS[0],
    { key: 'ip', title: '地址', dataIndex: 'ip', width: 140 },
    {
      key: 'ops',
      title: '操作',
      width: 80,
      render: () => <RowActions actions={[{ key: 'retry', label: '重试', onClick: vi.fn() }]} />,
    },
  ]
  render(
    <DataTable<Row>
      variant="inset"
      columns={expand ? columns.slice(0, 2) : columns}
      expansion={
        expand
          ? rowExpansion<Row>({
              name: (r) => r.name,
              show: msg.common.expandDetail,
              hide: msg.common.collapseDetail,
              render: (r) => r.id,
            })
          : undefined
      }
      rowKey={(r) => r.id}
      data={[{ id: '1', name: 'web-01', ip: '10.0.0.1' }]}
      query={LOADED}
      empty={{ title: '没有主机' }}
    />,
  )
  const row = screen.getByText('10.0.0.1').closest('dd')
  const button = screen.getByRole('button', { name: expand ? '展开详情 · web-01' : '重试' })
  expect(row?.contains(button)).toBe(true)
  expect(button.closest('.-mr-2, .-mx-1\\.5')).toBeNull()
  if (expand) {
    fireEvent.click(button)
    expect(screen.getByRole('button', { name: '收起详情 · web-01' })).toBeTruthy()
  }
})

it('工具栏里的目录、说明不是条件：手机上直接显示，不藏进“筛选”', () => {
  render(<Toolbar onRefresh={vi.fn()}>根目录</Toolbar>)
  expect(screen.getByText('根目录')).toBeTruthy()
  expect(screen.queryByRole('button', { name: msg.common.filter })).toBeNull()
})
