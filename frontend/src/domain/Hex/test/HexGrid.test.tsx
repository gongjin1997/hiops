import { afterEach, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { HexGrid, HexLegend, hexSizeFor, type HexGroup, type HexMode } from '../HexGrid'
import { summarize } from '../aggregate'

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
})

const labels = { ok: '正常', warn: '告警', err: '失联', idle: '未接入' }
const normal = { mode: 'node' as const, labels, ariaLabel: '主机列表' }

function make(key: string, count: number, states: string[] = ['ok'], name = key): HexGroup {
  return {
    key,
    name,
    items: Array.from({ length: count }, (_, i) => ({
      id: key + '-' + i,
      name: key + ' 主机 ' + i,
      state: states[i] ?? states[0],
    })),
  }
}

const grid = () => screen.getByRole('grid')
const cells = () => screen.getAllByRole('gridcell')
const active = () => document.getElementById(grid().getAttribute('aria-activedescendant')!)
const path = (element: Element) => element.querySelector('path')!
const fill = (element: Element) => path(element).getAttribute('fill')
const large = () => [make('甲', 4998), make('乙', 3, ['ok', 'warn', 'err'])]

it('调测聚合保留非成功结果和检查中的数量，失败优先，豁免排在通过前', () => {
  const counts = summarize('check', [
    make('done', 4, ['ok', 'waived', 'skipped', 'ok']),
    make('live', 3, ['running', 'pending', 'unconfigured']),
    make('alert', 3, ['running', 'warn', 'err']),
  ]).summaries
  expect(counts.get('done')?.state).toBe('waived')
  expect(counts.get('live')?.state).toBe('running')
  expect(counts.get('live')?.counts.get('unconfigured')).toBe(1)
  expect(counts.get('alert')?.state).toBe('err')
})

it('运行图中待确认与失败独立计数，有待确认项才显示对应图例', () => {
  const labels = {
    ok: '成功',
    run: '运行',
    warn: '结果待确认',
    err: '失败',
    wait: '等待',
    skip: '终止',
  }
  const props = { mode: 'run' as const, labels, hidden: [], onToggle: vi.fn() }
  const { rerender } = render(<HexLegend {...props} counts={{ ok: 1 }} />)
  expect(screen.queryByRole('button', { name: /结果待确认/ })).toBeNull()
  rerender(<HexLegend {...props} counts={{ ok: 1, warn: 2 }} />)
  fireEvent.click(screen.getByRole('button', { name: /结果待确认/ }))
  expect(props.onToggle).toHaveBeenCalledWith('warn')
  const groups = [make('a', 4999, ['ok', 'warn']), make('b', 2, ['warn', 'err'])]
  const totals = summarize('run', groups)
  expect(totals.warnings).toBe(2)
  expect(totals.errors).toBe(1)
  expect(totals.summaries.get('a')?.state).toBe('warn')
  expect(totals.summaries.get('b')?.state).toBe('err')
  rerender(<HexGrid mode="run" labels={labels} ariaLabel="运行" groups={groups} unit="台" />)
  expect(cells()).toHaveLength(2)
  expect(fill(cells()[0])).toBe('hsl(var(--hex-warn))')
  expect(fill(cells()[1])).toBe('hsl(var(--hex-err))')
})

it('保留原格宽和 500 / 501 可访问性边界', () => {
  expect([200, 201, 1000, 1001, 5000].map(hexSizeFor)).toEqual([28, 16, 16, 10, 10])
  const { rerender } = render(<HexGrid {...normal} groups={[make('组', 500)]} />)
  expect(cells()).toHaveLength(500)
  rerender(<HexGrid {...normal} groups={[make('组', 501)]} />)
  expect(screen.queryByRole('grid')).toBeNull()
  expect(screen.getByRole('img').getAttribute('aria-label')).toContain(
    '501 台，异常 0。逐台浏览请切换到表格视图',
  )
})

it('5000 台仍绘制 5000 格。跨组累计 5001 台只绘制非空分组，再回到 5000 台还原', () => {
  const groups = [make('甲', 4999), make('乙', 1)]
  const { container, rerender } = render(<HexGrid {...normal} size={10} groups={groups} />)
  expect(container.querySelectorAll('svg g')).toHaveLength(5000)
  rerender(<HexGrid {...normal} size={10} groups={[...groups, make('丙', 1), make('空', 0)]} />)
  expect(cells()).toHaveLength(3)
  expect(container.querySelectorAll('svg g')).toHaveLength(3)
  expect(screen.getByText('5001 台')).toBeTruthy()
  fireEvent.click(cells()[2])
  expect(cells()).toHaveLength(1)
  rerender(<HexGrid {...normal} size={10} groups={groups} />)
  expect(screen.queryByText('返回分组')).toBeNull()
  expect(container.querySelectorAll('svg g')).toHaveLength(5000)
})

it.each<[HexMode, string[]]>([
  ['node', ['err', 'warn', 'idle', 'ok']],
  ['check', ['err', 'warn', 'idle', 'ok']],
  ['run', ['err', 'run', 'wait', 'skip', 'ok']],
  ['version', ['idle', 'v3', 'v2', 'v1']],
])('%s 每个级别在后出现也能代表整组，计数不改变输入', (mode, order) => {
  for (let i = 0; i < order.length; i++) {
    const states = order.slice(i).reverse()
    const group = make('x', states.length, states)
    const summary = summarize(mode, [group]).summaries.get('x')!
    expect(summary.state).toBe(order[i])
    expect([...summary.counts.values()].reduce((a, n) => a + n, 0)).toBe(states.length)
    expect(group.items.map((o) => o.state)).toEqual(states)
  }
})

it('组名相同仍按键区分，悬停列出真实合计、各状态和未知项，图例不改变最差值', () => {
  const groups = [
    make('a', 4996, ['ok'], '同名'),
    make('b', 5, ['ok', 'warn', 'err', 'err', 'other'], '同名'),
  ]
  render(<HexGrid {...normal} groups={groups} unit="个" hidden={['err']} onlyBad badFirst />)
  const cell = cells()[0]
  expect(fill(cell)).toBe('hsl(var(--hex-err))')
  expect(fill(cells()[1])).toBe('hsl(var(--success-quiet))')
  expect(cell.getAttribute('aria-label')).toContain('未知 1 个')
  fireEvent.mouseEnter(cell)
  const tip = screen.getByRole('tooltip')
  expect(tip.textContent).toContain('5 个')
  expect(Array.from(tip.querySelectorAll('dd'), (e) => e.textContent)).toEqual([
    '1 个',
    '1 个',
    '2 个',
    '0 个',
    '1 个',
  ])
  expect(screen.getByText('失联 2')).toBeTruthy()
  fireEvent.mouseLeave(cell)
  expect(screen.queryByRole('tooltip')).toBeNull()
})

it('键盘聚焦和鼠标指向同一份摘要，回车进入时落到已选成员，返回定位原组', async () => {
  const user = userEvent.setup()
  const groups = large(),
    onSelect = vi.fn(),
    onOpen = vi.fn()
  const selected = new Set(['甲-22', '乙-1'])
  render(
    <HexGrid {...normal} groups={groups} selected={selected} onSelect={onSelect} onOpen={onOpen} />,
  )
  await user.tab()
  expect(document.activeElement).toBe(grid())
  expect(active()).toBe(cells()[0])
  expect(active()?.querySelector('path[stroke="hsl(var(--ring))"]')).toBeTruthy()
  await user.keyboard('{ArrowRight}')
  expect(active()).toBe(cells()[1])
  expect(screen.getByRole('tooltip').textContent).toContain('乙')
  await user.keyboard('{Escape}')
  expect(screen.queryByRole('tooltip')).toBeNull()
  await user.keyboard('{Enter}')
  expect(onSelect).not.toHaveBeenCalled()
  expect(onOpen).not.toHaveBeenCalled()
  expect(cells()).toHaveLength(3)
  expect(document.activeElement).toBe(screen.getByRole('button', { name: '返回分组' }))
  await user.tab()
  expect(active()).toBe(cells()[1])
  expect(active()?.getAttribute('aria-selected')).toBe('true')
  await user.keyboard('{ArrowRight} {Enter}')
  expect(onSelect).toHaveBeenCalledWith(new Set(['甲-22', '乙-1', '乙-2']))
  expect(onOpen.mock.calls[0][0]).toBe(groups[1].items[2])
  expect(selected.size).toBe(2)
  await user.keyboard('{Escape}')
  expect(document.activeElement).toBe(grid())
  expect(active()).toBe(cells()[1])
  await user.keyboard(' ')
  expect(cells()).toHaveLength(3)
  expect(onSelect).toHaveBeenCalledTimes(1)
})

it('原选择回调只接收真实 ID，原打开回调只接收真实项，不能用分组标识批选', () => {
  const groups = large(),
    onSelect = vi.fn(),
    onOpen = vi.fn()
  render(
    <HexGrid
      {...normal}
      groups={groups}
      selected={new Set(['甲-1'])}
      onOpen={onOpen}
      onSelect={onSelect}
    />,
  )
  fireEvent.click(cells()[1], { shiftKey: true })
  expect(onSelect).not.toHaveBeenCalled()
  expect(onOpen).not.toHaveBeenCalled()
  fireEvent.click(cells()[0], { shiftKey: true })
  expect(onSelect).toHaveBeenCalledWith(new Set(['甲-1', '乙-0']))
  fireEvent.click(cells()[1])
  expect(onOpen.mock.calls[0][0]).toBe(groups[1].items[1])
  fireEvent.click(screen.getByRole('button', { name: '返回分组' }))
  expect(active()).toBe(cells()[1])
})

it('单组自身超过 5000 也能进入成员层，不会递归聚合或丢失回调', () => {
  const one = make('single', 5001, ['ok', 'err'])
  const onOpen = vi.fn()
  const { container } = render(<HexGrid {...normal} groups={[one]} onOpen={onOpen} />)
  expect(cells()).toHaveLength(1)
  fireEvent.click(cells()[0])
  expect(screen.getByRole('img').getAttribute('aria-label')).toContain('5001 台，异常 1')
  const members = container.querySelectorAll('svg g')
  expect(members).toHaveLength(5001)
  fireEvent.click(members[5000])
  expect(onOpen.mock.calls[0][0]).toBe(one.items[5000])
})

it('刷新、重新排序和分组移除按键定位，空组不残留', async () => {
  const groups = large()
  const { rerender } = render(<HexGrid {...normal} groups={groups} />)
  const user = userEvent.setup()
  await user.tab()
  await user.keyboard('{ArrowRight}')
  const altered = make('乙', 3, ['warn'])
  rerender(<HexGrid {...normal} groups={[altered, groups[0]]} />)
  expect(active()).toBe(cells()[0])
  expect(fill(active()!)).toBe('hsl(var(--hex-warn))')
  await user.keyboard('{Enter}')
  expect(cells()).toHaveLength(3)
  rerender(<HexGrid {...normal} groups={[make('丙', 5001)]} />)
  expect(screen.queryByText('返回分组')).toBeNull()
  expect(cells()).toHaveLength(1)
  expect(active()).toBe(cells()[0])
  rerender(<HexGrid {...normal} groups={groups} />)
  expect(cells()).toHaveLength(2)
})

it('超过 500 组仍提供按组进入的键盘路径，返回恢复选择器', async () => {
  const user = userEvent.setup()
  const groups = Array.from({ length: 501 }, (_, i) => make(String(i), 10))
  render(<HexGrid {...normal} groups={groups} />)
  expect(screen.queryByRole('grid')).toBeNull()
  expect(screen.getByRole('img').getAttribute('aria-label')).toContain('5010 台')
  const select = screen.getByRole('combobox', { name: '选择分组' })
  await user.selectOptions(select, '500')
  await user.tab()
  await user.keyboard('{Enter}')
  expect(cells()).toHaveLength(10)
  expect(cells()[0].getAttribute('aria-label')).toContain('500 主机 0')
  await user.keyboard('{Escape}')
  expect(document.activeElement).toBe(screen.getByRole('combobox'))
  expect((document.activeElement as HTMLSelectElement).value).toBe('500')
})

it('普通图仍能跨组移动，空白列表没有伪造的格子', async () => {
  const user = userEvent.setup()
  const { rerender } = render(<HexGrid {...normal} groups={[make('甲', 2), make('乙', 2)]} />)
  await user.tab()
  await user.keyboard('{PageDown}')
  expect(active()).toBe(cells()[2])
  await user.keyboard('{PageUp}')
  expect(active()).toBe(cells()[0])
  rerender(<HexGrid {...normal} groups={[]} />)
  expect(screen.queryAllByRole('gridcell')).toHaveLength(0)
  expect(grid().hasAttribute('aria-activedescendant')).toBe(false)
})

it('首次定位已选分组。变更模式不残留旧分组，复用公开的 size 不影响 5001 的判定', () => {
  const groups = large()
  const { rerender } = render(
    <HexGrid {...normal} size={10} selected={new Set(['乙-2'])} groups={groups} />,
  )
  expect(active()).toBe(cells()[1])
  fireEvent.click(active()!)
  expect(active()).toBe(cells()[2])
  rerender(<HexGrid mode="check" ariaLabel="检查" labels={labels} groups={groups} />)
  expect(screen.queryByText('返回分组')).toBeNull()
  expect(active()).toBe(cells()[0])
})

it('同页多图的分组键相同也不共用活动格，异常计数使用成员数', () => {
  const groups = [make('a', 4999, ['err']), make('b', 2, ['warn'])]
  render(
    <>
      <HexGrid {...normal} groups={groups} />
      <HexGrid {...normal} groups={groups} />
    </>,
  )
  const ids = screen.getAllByRole('grid').map((g) => g.getAttribute('aria-activedescendant'))
  expect(new Set(ids).size).toBe(2)
  expect(screen.getAllByText('失联 4999')).toHaveLength(2)
  expect(screen.getAllByText('告警 2')).toHaveLength(2)
})

function centerOf(cell: Element) {
  const d = path(cell).getAttribute('d') ?? ''
  const pts = [...d.matchAll(/Q([0-9.-]+) ([0-9.-]+)/g)].map(
    (m) => [Number(m[1]), Number(m[2])] as const,
  )
  return {
    cx: Math.round((pts.reduce((a, p) => a + p[0], 0) / pts.length) * 100) / 100,
    cy: Math.round((pts.reduce((a, p) => a + p[1], 0) / pts.length) * 100) / 100,
  }
}

it('原位删除留空不左移、新增排到组尾，复用同节点刷新状态与悬停文案不挪位', () => {
  vi.spyOn(HTMLElement.prototype, 'clientWidth', 'get').mockReturnValue(240)
  const g0: HexGroup = {
    key: 'core',
    name: '核心交易',
    items: [
      { id: 'h0', name: '主机 0', state: 'ok', why: '正常' },
      { id: 'h1', name: '主机 1', state: 'ok', why: '初始正常' },
      { id: 'h2', name: '主机 2', state: 'warn', why: '负载偏高' },
    ],
  }
  const { rerender } = render(<HexGrid {...normal} size={28} groups={[g0]} />)
  const c0 = centerOf(cells()[0])
  const c1 = centerOf(cells()[1])
  const c2 = centerOf(cells()[2])
  const h1NodeBefore = document.getElementById('hex-h1')
  expect(c1.cx - c0.cx).toBeCloseTo(28, 1)

  // 悬停 h1 后删除 h0 并同时更新 h1 状态与原因：h1 坐标和 DOM 节点保持不变，悬停文案同步刷新
  fireEvent.mouseEnter(h1NodeBefore!)
  expect(screen.getByText('初始正常')).toBeTruthy()
  const g1: HexGroup = {
    key: 'core',
    name: '核心交易',
    items: [
      { id: 'h1', name: '主机 1', state: 'err', why: '心跳超时' },
      { id: 'h2', name: '主机 2', state: 'warn', why: '负载偏高' },
    ],
  }
  rerender(<HexGrid {...normal} size={28} groups={[g1]} />)
  expect(cells()).toHaveLength(2)
  expect(screen.getByText('2 台')).toBeTruthy()
  expect(document.getElementById('hex-h1')).toBe(h1NodeBefore)
  expect(centerOf(document.getElementById('hex-h1')!)).toEqual(c1)
  expect(centerOf(document.getElementById('hex-h2')!)).toEqual(c2)
  expect(fill(document.getElementById('hex-h1')!)).toBe('hsl(var(--hex-err))')
  expect(screen.getByText('心跳超时')).toBeTruthy()

  // 新增主机即使排在输入数组最前，也排在组尾（不回填 h0 留下的槽位 0）
  const g2: HexGroup = {
    key: 'core',
    name: '核心交易',
    items: [{ id: 'h-new', name: '新增主机', state: 'ok' }, ...g1.items],
  }
  rerender(<HexGrid {...normal} size={28} groups={[g2]} />)
  expect(cells()).toHaveLength(3)
  expect(centerOf(document.getElementById('hex-h1')!)).toEqual(c1)
  expect(centerOf(document.getElementById('hex-h2')!)).toEqual(c2)
  const cNew = centerOf(document.getElementById('hex-h-new')!)
  expect(cNew.cx).toBeCloseTo(c2.cx + 28, 1)
  expect(cNew.cy).toEqual(c2.cy)
})

it('键盘方向键跳过删空位与整行空位，焦点格被删后平滑移至邻近存活格并保留选中', async () => {
  // width=140、w=28 -> 每行精确 4 列（行0: 0..3，行1: 4..7，行2: 8..11，行3: 12..13）
  vi.spyOn(HTMLElement.prototype, 'clientWidth', 'get').mockReturnValue(140)
  const user = userEvent.setup()
  const base = make('g', 14)
  const onSelect = vi.fn()
  const selected = new Set(['g-2', 'g-13'])
  const { rerender } = render(
    <HexGrid {...normal} size={28} groups={[base]} selected={selected} onSelect={onSelect} />,
  )

  // 删除槽位 1、槽位 6（h2 正下方）以及整行 2（槽位 8..11）
  const removed = new Set(['g-1', 'g-6', 'g-8', 'g-9', 'g-10', 'g-11'])
  const filtered: HexGroup = { ...base, items: base.items.filter((it) => !removed.has(it.id)) }
  rerender(
    <HexGrid {...normal} size={28} groups={[filtered]} selected={selected} onSelect={onSelect} />,
  )

  expect(document.getElementById('hex-g-2')!.getAttribute('aria-selected')).toBe('true')
  expect(document.getElementById('hex-g-13')!.getAttribute('aria-selected')).toBe('true')

  await user.tab()
  expect(active()?.id).toBe('hex-g-0')
  // ArrowRight 跳过空位 1 直达 g-2
  await user.keyboard('{ArrowRight}')
  expect(active()?.id).toBe('hex-g-2')
  // ArrowLeft 跳过空位 1 回到 g-0
  await user.keyboard('{ArrowLeft}')
  expect(active()?.id).toBe('hex-g-0')
  // 到 g-2 后按 ArrowDown：行 1 同列槽位 6 已空，就近落到行 1 邻近格 g-5
  await user.keyboard('{ArrowRight}{ArrowDown}')
  expect(active()?.id).toBe('hex-g-5')
  // 再按 ArrowDown：整行 2 均空，跳过行 2 直达行 3 同列 g-13
  await user.keyboard('{ArrowDown}')
  expect(active()?.id).toBe('hex-g-13')
  // ArrowUp 跳过空行 2 回到 g-5
  await user.keyboard('{ArrowUp}')
  expect(active()?.id).toBe('hex-g-5')

  // 当前焦点格 g-5 被删后，焦点平滑移到同组后继存活格 g-7，不丢活动格
  const withoutFocused: HexGroup = {
    ...filtered,
    items: filtered.items.filter((it) => it.id !== 'g-5'),
  }
  rerender(
    <HexGrid
      {...normal}
      size={28}
      groups={[withoutFocused]}
      selected={selected}
      onSelect={onSelect}
    />,
  )
  expect(active()?.id).toBe('hex-g-7')
  await user.keyboard(' ')
  expect(onSelect).toHaveBeenCalledWith(new Set(['g-2', 'g-13', 'g-7']))
})

it('切换异常优先、显式排序 layoutKey 或切换分组时清空空位重新排位；异常优先保持开启时普通刷新不跳位', () => {
  vi.spyOn(HTMLElement.prototype, 'clientWidth', 'get').mockReturnValue(240)
  const g: HexGroup = {
    key: 'core',
    name: '核心交易',
    items: [
      { id: 'h0', name: '主机 0', state: 'ok' },
      { id: 'h1', name: '主机 1', state: 'ok' },
      { id: 'h2', name: '主机 2', state: 'err' },
    ],
  }
  const { rerender } = render(<HexGrid {...normal} size={28} groups={[g]} layoutKey="name" />)
  const slot0 = centerOf(document.getElementById('hex-h0')!)
  const slot1 = centerOf(document.getElementById('hex-h1')!)

  // 先删 h0 留空
  const afterDel: HexGroup = { ...g, items: [g.items[1]!, g.items[2]!] }
  rerender(<HexGrid {...normal} size={28} groups={[afterDel]} layoutKey="name" />)
  expect(centerOf(document.getElementById('hex-h1')!)).toEqual(slot1)

  // 打开 badFirst：清空空位并把异常格 h2 排到槽位 0
  rerender(<HexGrid {...normal} size={28} groups={[afterDel]} layoutKey="name" badFirst />)
  expect(centerOf(document.getElementById('hex-h2')!)).toEqual(slot0)
  expect(centerOf(document.getElementById('hex-h1')!)).toEqual(slot1)

  // badFirst 持续开启期间的普通刷新（h1 变 warn、h2 恢复 ok）：只换颜色不挪格子
  const refreshed: HexGroup = {
    ...g,
    items: [
      { id: 'h1', name: '主机 1', state: 'warn' },
      { id: 'h2', name: '主机 2', state: 'ok' },
    ],
  }
  rerender(<HexGrid {...normal} size={28} groups={[refreshed]} layoutKey="name" badFirst />)
  expect(centerOf(document.getElementById('hex-h2')!)).toEqual(slot0)
  expect(centerOf(document.getElementById('hex-h1')!)).toEqual(slot1)

  // 显式切换排序 layoutKey（如按状态/名称重排）：按新规则重新紧凑排位
  rerender(<HexGrid {...normal} size={28} groups={[refreshed]} layoutKey="state" badFirst />)
  expect(centerOf(document.getElementById('hex-h1')!)).toEqual(slot0)
  expect(centerOf(document.getElementById('hex-h2')!)).toEqual(slot1)

  // 切换分组键再切回：消失分组的槽位记忆被清除，不再残留旧空位
  const otherGroup: HexGroup = { key: 'region-east', name: '华东区', items: refreshed.items }
  rerender(<HexGrid {...normal} size={28} groups={[otherGroup]} layoutKey="state" />)
  expect(centerOf(document.getElementById('hex-h1')!)).toEqual(slot0)
  rerender(<HexGrid {...normal} size={28} groups={[afterDel]} layoutKey="state" />)
  expect(centerOf(document.getElementById('hex-h1')!)).toEqual(slot0)
})

it('组件卸载后不保留旧槽位记忆，重挂后紧凑排列；5001 台钻入组内同样删除留空且汇总层无空组', () => {
  vi.spyOn(HTMLElement.prototype, 'clientWidth', 'get').mockReturnValue(240)
  const g = make('core', 3)
  const { rerender, unmount } = render(<HexGrid {...normal} size={28} groups={[g]} />)
  const slot0 = centerOf(document.getElementById('hex-core-0')!)
  const slot1 = centerOf(document.getElementById('hex-core-1')!)

  const delFirst: HexGroup = { ...g, items: g.items.slice(1) }
  rerender(<HexGrid {...normal} size={28} groups={[delFirst]} />)
  expect(centerOf(document.getElementById('hex-core-1')!)).toEqual(slot1)

  // 卸载后再挂载新实例：不得保留旧空位，core-1 应落回槽位 0
  unmount()
  render(<HexGrid {...normal} size={28} groups={[delFirst]} />)
  expect(centerOf(document.getElementById('hex-core-1')!)).toEqual(slot0)
  cleanup()

  // 5001+ 模式：钻入“乙”后删除首台（总量 5002 -> 5001 保持钻入态），剩余格坐标不变；返回汇总层仍只保留非空分组
  const big = [make('甲', 4999), make('乙', 3, ['ok', 'warn', 'err'])]
  const view = render(<HexGrid {...normal} groups={big} />)
  expect(cells()).toHaveLength(2)
  fireEvent.click(cells()[1])
  expect(cells()).toHaveLength(3)
  const drilledSlot1 = centerOf(cells()[1])
  const bigDel = [big[0]!, { ...big[1]!, items: big[1]!.items.slice(1) }]
  view.rerender(<HexGrid {...normal} groups={bigDel} />)
  expect(cells()).toHaveLength(2)
  expect(centerOf(cells()[0])).toEqual(drilledSlot1)
  fireEvent.click(screen.getByRole('button', { name: '返回分组' }))
  expect(cells()).toHaveLength(2)
})
