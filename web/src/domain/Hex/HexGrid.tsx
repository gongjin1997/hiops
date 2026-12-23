// 蜂窝图（DESIGN.md 5.19）。超过 5000 个成员时，先按调用方提供的分组汇总，进入组内再逐项展示。
import {
  Fragment,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type KeyboardEvent,
  type MouseEvent,
  type ReactNode,
} from 'react'
import { msg } from '@/i18n'
import { cssVar } from '@/lib/palette'
import { labelOf, type Tone } from '@/lib/status'
import { GROUP_THRESHOLD, KEYBOARD_LIMIT, summarize } from './aggregate'
import { GroupTip, groupDescription } from './GroupTip'
import t from './i18n/zh-CN/hex.json'
import s from './hex.module.css'
import { StatusDot } from '@/kit'

export type HexMode = 'node' | 'run' | 'check' | 'version'
type Kind = 'ok' | 'run' | 'warn' | 'err' | 'idle' | 'skip' | 'c1' | 'c2' | 'c3'

/** 各模式的状态（图例按这个顺序排）：[状态键, 画法, 状态点的类别] */
const MODES: Record<HexMode, [string, Kind, Tone][]> = {
  node: [
    ['ok', 'ok', 'success'],
    ['warn', 'warn', 'warning'],
    ['err', 'err', 'error'],
    ['idle', 'idle', 'neutral'],
    ['unknown', 'skip', 'neutral'],
  ],
  run: [
    ['ok', 'ok', 'success'],
    ['run', 'run', 'processing'],
    ['err', 'err', 'error'],
    ['wait', 'idle', 'neutral'],
    ['skip', 'skip', 'neutral'],
  ],
  check: [
    ['ok', 'ok', 'success'],
    ['warn', 'warn', 'warning'],
    ['err', 'err', 'error'],
    ['idle', 'idle', 'neutral'],
  ],
  version: [
    ['v1', 'c1', 'neutral'],
    ['v2', 'c2', 'neutral'],
    ['v3', 'c3', 'neutral'],
    ['idle', 'idle', 'neutral'],
  ],
}
const FILL: Record<Kind, string> = {
  ok: cssVar('hex-ok'),
  run: cssVar('hex-run'),
  warn: cssVar('hex-warn'),
  err: cssVar('hex-err'),
  idle: cssVar('hex-idle'),
  skip: cssVar('hex-idle'),
  c1: cssVar('chart-1'),
  c2: cssVar('chart-2'),
  c3: cssVar('chart-3'),
}
const BAD = new Set<Kind>(['err', 'warn'])
const SQ3 = Math.sqrt(3)

export interface HexItem {
  id: string
  /** 该模式下的状态键 */
  state: string
  name: string
  ip?: string
  /** 一句原因：“2 分钟内没有心跳，最后一次 14:29:51” */
  why?: string
  /** 版本分布模式：具体版本号 */
  version?: string
}

export interface HexGroup {
  key: string
  name: string
  items: HexItem[]
}

/** 格宽按台数取档（同一张图里格子一样大）。 */
export function hexSizeFor(count: number): number {
  if (count <= 200) return 28
  if (count <= 1000) return 16
  return 10
}

function hexPath(cx: number, cy: number, r: number, rc: number): string {
  const v = Array.from({ length: 6 }, (_, k) => {
    const a = (Math.PI / 180) * (-90 + 60 * k)
    return [cx + r * Math.cos(a), cy + r * Math.sin(a)] as const
  })
  const t = Math.min(0.45, rc / r)
  const lerp = (p: readonly number[], q: readonly number[], f: number) => [
    p[0]! + (q[0]! - p[0]!) * f,
    p[1]! + (q[1]! - p[1]!) * f,
  ]
  let d = ''
  for (let k = 0; k < 6; k += 1) {
    const p = v[k]!
    const a = lerp(p, v[(k + 5) % 6]!, t)
    const b = lerp(p, v[(k + 1) % 6]!, t)
    d += `${k ? 'L' : 'M'}${a[0]!.toFixed(2)} ${a[1]!.toFixed(2)}Q${p[0].toFixed(2)} ${p[1].toFixed(2)} ${b[0]!.toFixed(2)} ${b[1]!.toFixed(2)}`
  }
  return `${d}Z`
}

function Glyph({ kind, cx, cy, w }: { kind: Kind; cx: number; cy: number; w: number }) {
  if (w < 16) return null
  const g = w * 0.26
  if (kind === 'err')
    return (
      <rect
        x={cx - g / 2}
        y={cy - g / 2}
        width={g}
        height={g}
        rx={1}
        fill={cssVar('card')}
        pointerEvents="none"
      />
    )
  if (kind === 'warn')
    return (
      <rect
        x={cx - g / 2}
        y={cy - g / 2}
        width={g}
        height={g}
        rx={1}
        fill={cssVar('foreground')}
        transform={`rotate(45 ${cx} ${cy})`}
        pointerEvents="none"
      />
    )
  if (kind === 'run') {
    const rr = w * 0.17
    const sw = Math.max(1.5, w * 0.07)
    const c = 2 * Math.PI * rr
    return (
      <circle
        className={s.ring}
        cx={cx}
        cy={cy}
        r={rr}
        fill="none"
        stroke={cssVar('card')}
        strokeWidth={sw}
        strokeDasharray={`${c * 0.72} ${c * 0.28}`}
        strokeLinecap="round"
        pointerEvents="none"
      />
    )
  }
  return null
}

function Cell({
  kind,
  cx,
  cy,
  r,
  w,
  dim,
}: {
  kind: Kind
  cx: number
  cy: number
  r: number
  w: number
  dim: boolean
}) {
  const rc = Math.max(1, w * 0.08)
  const hollow = kind === 'idle' || kind === 'skip'
  return (
    <>
      <path
        className={[s.cell, dim ? 'opacity-[0.28]' : ''].join(' ')}
        d={hexPath(cx, cy, hollow ? r - 0.75 : r, rc)}
        fill={FILL[kind]}
        stroke={hollow ? cssVar('hex-idle-line') : undefined}
        strokeWidth={hollow ? 1.5 : undefined}
        strokeDasharray={kind === 'skip' ? '2.5 2' : undefined}
      />
      {!dim && <Glyph kind={kind} cx={cx} cy={cy} w={w} />}
    </>
  )
}

export function hexStates(mode: HexMode) {
  return MODES[mode]
}

/** 图例：每个状态一个开关，带格子样例、名称和台数。关掉的状态在图里变淡（28%），不消失。 */
/** 健康图例里的“未确认”只在有这种主机时出现，平时不占地方。 */
/** states：只画这些状态的图例（页面用不到的状态不出现，比如选节点抽屉不推断“上一版本”）；不传时画该模式的全部状态 */
export function HexLegend({
  mode,
  counts,
  hidden,
  onToggle,
  labels,
  states,
}: {
  mode: HexMode
  counts: Record<string, number>
  hidden: string[]
  onToggle: (state: string) => void
  labels: Record<string, string>
  states?: string[]
}) {
  return (
    <div className={s.legend} role="group" aria-label={msg.common.legend}>
      {MODES[mode]
        .filter(([key]) => (states ? states.includes(key) : key !== 'unknown' || !!counts[key]))
        .map(([key, kind]) => {
          const off = hidden.includes(key)
          return (
            <button
              key={key}
              type="button"
              className={[s.li, off ? s.off : ''].join(' ')}
              aria-pressed={!off}
              onClick={() => onToggle(key)}
            >
              <svg width={14} height={16} viewBox="0 0 14 16" aria-hidden>
                <Cell kind={kind} cx={7} cy={8} r={7} w={12} dim={false} />
              </svg>
              {labelOf(labels, key, `hex.${mode}`)}
              <b>{counts[key] ?? 0}</b>
            </button>
          )
        })}
    </div>
  )
}

export interface HexGridProps {
  mode: HexMode
  groups: HexGroup[]
  /** 状态键 → 显示名（由页面按业务给出，如“失联”“未接入”） */
  labels: Record<string, string>
  hidden?: string[]
  onlyBad?: boolean
  badFirst?: boolean
  /** 显式重排键（切换分组方式或排序规则时传入；变化时清空本页留下的空位并按当前输入重新排位） */
  layoutKey?: string | number
  size?: number
  selected?: Set<string>
  onSelect?: (ids: Set<string>) => void
  onOpen?: (item: HexItem) => void
  /** 计量单位：“台”“个” */
  unit?: string
  /** 悬停卡片的最后一行：能做什么 */
  hint?: string
  /** 分组的异常数怎么叫：“失联”“失败” */
  badLabel?: string
  warnLabel?: string
  /** 两列排布（组都比较小时） */
  twoColumns?: boolean
  ariaLabel: string
}

export function HexGrid(props: HexGridProps) {
  const total = props.groups.reduce((n, group) => n + group.items.length, 0)
  return total > GROUP_THRESHOLD ? (
    <GroupedGrid key={props.mode} {...props} />
  ) : (
    <Cells {...props} />
  )
}

interface Overview {
  data: ReturnType<typeof summarize>
  names: Map<string, string>
}

function GroupedGrid(props: HexGridProps) {
  const { mode, labels, groups, selected, unit = msg.common.unitHost } = props
  const data = useMemo(() => summarize(mode, groups, selected), [mode, groups, selected])
  const list = Array.from(data.summaries.values())
  const names = new Map(MODES[mode].map(([key]) => [key, labelOf(labels, key, `hex.${mode}`)]))
  if (list.some((item) => item.counts.has('unknown'))) names.set('unknown', t.unknown)
  const [opened, setOpened] = useState<string | null>(null)
  const [last, setLast] = useState<string | null>(null)
  const active = opened === null ? undefined : data.summaries.get(opened)
  const current = last === null ? undefined : data.summaries.get(last)
  const picker = useRef<HTMLSelectElement>(null)
  const back = useRef<HTMLButtonElement>(null)
  const many = list.length > KEYBOARD_LIMIT
  const show = (key: string) => {
    setLast(key)
    setOpened(key)
  }
  const close = () => setOpened(null)

  // 数据刷新后只按键定位，不让已消失的分组在下一次刷新时自动打开。
  useLayoutEffect(() => {
    if (opened !== null && !active) setOpened(null)
  }, [opened, active])
  useLayoutEffect(() => {
    if (opened !== null) back.current?.focus()
    else if (last !== null && many) picker.current?.focus()
  }, [opened, last, many])

  if (active) {
    return (
      <div
        onKeyDown={(e) => {
          if (e.key === 'Escape') {
            e.preventDefault()
            e.stopPropagation()
            close()
          }
        }}
      >
        <div className={s.tools}>
          <button ref={back} type="button" onClick={close}>
            {t.return}
          </button>
          {active.selected > 0 && <span>{msg.common.selected(String(active.selected), unit)}</span>}
        </div>
        <Cells
          key={active.group.key}
          {...props}
          groups={[active.group]}
          twoColumns={false}
          ariaLabel={`${props.ariaLabel}${msg.common.titleSep}${active.group.name}`}
          size={hexSizeFor(active.group.items.length)}
          initial={active.firstSelected}
          drill
        />
      </div>
    )
  }

  const items = list.map(({ group, state }) => ({ id: group.key, name: group.name, state }))
  const name = `${t.summary}${msg.common.titleSep}${items.length} ${t.groupUnit}`
  const start = current ?? list.find((item) => item.selected)
  const choice = start ?? list[0]!
  return (
    <div>
      {many && (
        <div className={s.tools}>
          <select
            ref={picker}
            aria-label={t.choose}
            value={choice.group.key}
            onChange={(e) => setLast(e.target.value)}
          >
            {list.map((item) => (
              <option key={item.group.key} value={item.group.key}>
                {groupDescription(item, names, unit)}
              </option>
            ))}
          </select>
          <button type="button" onClick={() => show(choice.group.key)}>
            {t.inspect}
          </button>
        </div>
      )}
      <Cells
        {...props}
        groups={[{ key: 'summary', name, items }]}
        twoColumns={false}
        size={hexSizeFor(items.length)}
        overview={{ data, names }}
        initial={start?.group.key}
        restore={last !== null && !many}
        selected={undefined}
        onSelect={undefined}
        onOpen={(it) => show(it.id)}
      />
    </div>
  )
}

interface CellsProps extends HexGridProps {
  overview?: Overview
  initial?: string
  drill?: boolean
  restore?: boolean
}

interface SlotState {
  mode: HexMode
  badFirst: boolean
  layoutKey: string | number | undefined
  /** groupKey -> 有序槽位表；null 代表本页生命周期内被删除后保留的空位 */
  groups: Map<string, (string | null)[]>
}

interface LaidCell {
  it: HexItem
  slot: number
  cx: number
  cy: number
  row: number
  col: number
}

interface LaidGroup {
  key: string
  name: string
  items: HexItem[]
  slotCount: number
  cells: LaidCell[]
  byId: Map<string, LaidCell>
}

function uniqueItems(items: HexItem[]): HexItem[] {
  const seen = new Set<string>()
  const out: HexItem[] = []
  for (const it of items) {
    if (seen.has(it.id)) continue
    seen.add(it.id)
    out.push(it)
  }
  return out
}

function sortItems(items: HexItem[], badFirst: boolean, kindOf: (st: string) => Kind): HexItem[] {
  if (!badFirst) return items
  return [...items].sort(
    (a, b) => Number(BAD.has(kindOf(b.state))) - Number(BAD.has(kindOf(a.state))),
  )
}

function reconcileSlots(
  prev: SlotState | null,
  mode: HexMode,
  badFirst: boolean,
  layoutKey: string | number | undefined,
  groups: HexGroup[],
  kindOf: (st: string) => Kind,
): SlotState {
  const reset =
    !prev || prev.mode !== mode || prev.badFirst !== badFirst || prev.layoutKey !== layoutKey
  const nextGroups = new Map<string, (string | null)[]>()
  for (const g of groups) {
    const items = uniqueItems(g.items)
    if (!items.length) continue
    const prevSlots = reset ? undefined : prev.groups.get(g.key)
    if (!prevSlots) {
      nextGroups.set(
        g.key,
        sortItems(items, badFirst, kindOf).map((it) => it.id),
      )
      continue
    }
    const present = new Set(items.map((it) => it.id))
    const placed = new Set<string>()
    const slots: (string | null)[] = prevSlots.map((id) => {
      if (id !== null && present.has(id) && !placed.has(id)) {
        placed.add(id)
        return id
      }
      return null
    })
    for (const it of items) {
      if (!placed.has(it.id)) {
        placed.add(it.id)
        slots.push(it.id)
      }
    }
    nextGroups.set(g.key, slots)
  }
  return { mode, badFirst, layoutKey, groups: nextGroups }
}

function Cells({ overview, initial, drill, restore, ...props }: CellsProps) {
  const {
    mode,
    groups,
    labels,
    hidden = [],
    onlyBad,
    badFirst,
    layoutKey,
    selected,
    onSelect,
    onOpen,
    unit = msg.common.unitHost,
    hint,
    badLabel,
    warnLabel,
    twoColumns,
    ariaLabel,
  } = props
  const wrapRef = useRef<HTMLDivElement>(null)
  const slotStateRef = useRef<SlotState | null>(null)
  const lastFocusRef = useRef<{ groupKey: string; slot: number } | null>(null)
  const [width, setWidth] = useState(800)
  useLayoutEffect(() => {
    const el = wrapRef.current
    if (!el) return
    setWidth(el.clientWidth)
    if (typeof ResizeObserver === 'undefined') return
    const ro = new ResizeObserver(() => setWidth(el.clientWidth))
    ro.observe(el)
    return () => ro.disconnect()
  }, [])

  const total = groups.reduce((a, g) => a + g.items.length, 0)
  const w = props.size ?? hexSizeFor(total)
  const gap = w <= 10 ? 1 : 2
  const R = w / SQ3
  const r = R - gap / SQ3
  const pitchY = 1.5 * R
  const kinds = useMemo(
    () =>
      Object.fromEntries(MODES[mode].map(([k, kind, tone]) => [k, { kind, tone }])) as Record<
        string,
        { kind: Kind; tone: Tone }
      >,
    [mode],
  )
  const kindOf = (st: string): Kind => kinds[st]?.kind ?? 'idle'
  const colWidth = twoColumns ? (width - 40) / 2 : width
  const cols = Math.max(1, Math.floor((colWidth - w / 2) / w))

  const posOf = (slot: number) => {
    const row = Math.floor(slot / cols)
    const col = slot % cols
    return { cx: w / 2 + col * w + (row % 2 ? w / 2 : 0), cy: R + row * pitchY, row, col }
  }

  // 原位槽位管理（DESIGN.md 5.19 行为 1）：仅针对成员层，汇总层（overview）按实时分组紧凑排布、不残留空组。
  const nextSlotState = overview
    ? null
    : reconcileSlots(slotStateRef.current, mode, Boolean(badFirst), layoutKey, groups, kindOf)
  useLayoutEffect(() => {
    slotStateRef.current = nextSlotState
  })

  const laid: LaidGroup[] = groups.map((g) => {
    const items = uniqueItems(g.items)
    const orderedSlots: (string | null)[] = overview
      ? sortItems(items, Boolean(badFirst), kindOf).map((it) => it.id)
      : (nextSlotState?.groups.get(g.key) ?? [])
    const itemById = new Map(items.map((it) => [it.id, it]))
    const cells: LaidCell[] = []
    const byId = new Map<string, LaidCell>()
    for (let slot = 0; slot < orderedSlots.length; slot += 1) {
      const id = orderedSlots[slot]
      if (id === null) continue
      const it = itemById.get(id)
      if (!it) continue
      const { cx, cy, row, col } = posOf(slot)
      const cell: LaidCell = { it, slot, cx, cy, row, col }
      cells.push(cell)
      byId.set(id, cell)
    }
    return { key: g.key, name: g.name, items, slotCount: orderedSlots.length, cells, byId }
  })

  const flat = laid.flatMap((g, gi) => g.cells.map((c) => ({ ...c, gi, groupKey: g.key })))
  const grid = total <= KEYBOARD_LIMIT
  const [focusId, setFocusId] = useState(initial)
  const first = flat.findIndex((f) => f.it.id === focusId)
  const fallbackFocus = (() => {
    if (first >= 0 || !flat.length) return first < 0 ? 0 : first
    const prevPos = lastFocusRef.current
    if (!prevPos) return 0
    const inGroup = flat
      .map((f, idx) => ({ f, idx }))
      .filter(({ f }) => f.groupKey === prevPos.groupKey)
    if (!inGroup.length) return 0
    const after = inGroup.find(({ f }) => f.slot >= prevPos.slot)
    return (after ?? inGroup[inGroup.length - 1]!).idx
  })()
  const focus = first >= 0 ? first : fallbackFocus
  const [hasFocus, setHasFocus] = useState(false)
  const [tipClosed, setTipClosed] = useState(false)
  const [keyboardCell, setKeyboardCell] = useState<SVGElement | null>(null)
  const [hover, setHover] = useState<{ groupKey: string; id: string; anchor: SVGElement } | null>(
    null,
  )
  const prefix = useId()
  const cellId = (id: string) =>
    overview || drill ? `${prefix}-hex-${encodeURIComponent(id)}` : `hex-${id}`
  const focused = flat[focus]
  const activeId = grid && focused ? cellId(focused.it.id) : undefined
  const grouped = !!overview
  useLayoutEffect(() => {
    lastFocusRef.current = focused ? { groupKey: focused.groupKey, slot: focused.slot } : null
    if (focusId !== undefined && first < 0 && focused && focused.it.id !== focusId) {
      setFocusId(focused.it.id)
    }
  }, [focused, focusId, first])
  useLayoutEffect(() => {
    if (restore) wrapRef.current?.focus({ preventScroll: true })
  }, [restore])
  useLayoutEffect(() => {
    const target = hasFocus && activeId ? document.getElementById(activeId) : null
    target?.scrollIntoView?.({ block: 'nearest', inline: 'nearest' })
    setKeyboardCell(grouped && target instanceof SVGElement ? target : null)
  }, [activeId, hasFocus, grouped])

  const toggleSel = (id: string) => {
    if (!onSelect) return
    const next = new Set(selected ?? [])
    if (next.has(id)) next.delete(id)
    else next.add(id)
    onSelect(next)
  }

  const onCellClick = (e: MouseEvent, it: HexItem) => {
    if (e.shiftKey && !overview) toggleSel(it.id)
    else onOpen?.(it)
  }

  const findVerticalTarget = (curIdx: number, dir: 1 | -1): number => {
    const cur = flat[curIdx]!
    const g = laid[cur.gi]!
    if (g.cells.length > 0) {
      const maxRow = g.cells[g.cells.length - 1]!.row
      for (let row = cur.row + dir; row >= 0 && row <= maxRow; row += dir) {
        const candidates = g.cells.filter((c) => c.row === row)
        if (!candidates.length) continue
        const exact = candidates.find((c) => c.col === cur.col)
        const picked =
          exact ??
          candidates.reduce((best, cand) => {
            const dxCand = Math.abs(cand.cx - cur.cx)
            const dxBest = Math.abs(best.cx - cur.cx)
            if (dxCand !== dxBest) return dxCand < dxBest ? cand : best
            return Math.abs(cand.col - cur.col) < Math.abs(best.col - cur.col) ? cand : best
          })
        const idx = flat.findIndex((f) => f.gi === cur.gi && f.slot === picked.slot)
        if (idx >= 0) return idx
      }
    }
    for (let gi = cur.gi + dir; gi >= 0 && gi < laid.length; gi += dir) {
      const idx = flat.findIndex((f) => f.gi === gi)
      if (idx >= 0) return idx
    }
    return curIdx
  }

  const onKeyDown = (e: KeyboardEvent) => {
    if (!grid || !flat.length) return
    const cur = flat[focus]
    if (!cur) return
    let next = focus
    if (e.key === 'Escape' && overview && (hover || !tipClosed)) {
      e.stopPropagation()
      setTipClosed(true)
      setHover(null)
      return
    }
    if (e.key === 'ArrowRight') next = Math.min(flat.length - 1, focus + 1)
    else if (e.key === 'ArrowLeft') next = Math.max(0, focus - 1)
    else if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      next = findVerticalTarget(focus, e.key === 'ArrowDown' ? 1 : -1)
    } else if (e.key === 'PageDown') {
      for (let gi = cur.gi + 1; gi < laid.length; gi += 1) {
        const idx = flat.findIndex((f) => f.gi === gi)
        if (idx >= 0) {
          next = idx
          break
        }
      }
    } else if (e.key === 'PageUp') {
      for (let gi = cur.gi - 1; gi >= 0; gi -= 1) {
        const idx = flat.findIndex((f) => f.gi === gi)
        if (idx >= 0) {
          next = idx
          break
        }
      }
    } else if (e.key === ' ') {
      e.preventDefault()
      if (overview) onOpen?.(cur.it)
      else toggleSel(cur.it.id)
      return
    } else if (e.key === 'Enter') {
      e.preventDefault()
      onOpen?.(cur.it)
      return
    } else return
    e.preventDefault()
    setHover(null)
    setTipClosed(false)
    setFocusId(flat[next]?.it.id)
  }

  const hoveredGi = hover ? laid.findIndex((g) => g.key === hover.groupKey) : -1
  const hoveredGroup = hoveredGi >= 0 ? laid[hoveredGi] : undefined
  const hoveredCell = hover && hoveredGroup ? hoveredGroup.byId.get(hover.id) : undefined
  const hovered =
    hover && hoveredGroup && hoveredCell
      ? { gi: hoveredGi, group: hoveredGroup, cell: hoveredCell, anchor: hover.anchor }
      : null
  const anchor = hovered?.anchor ?? (hasFocus && !tipClosed ? keyboardCell : null)
  const tip =
    overview && anchor && overview.data.summaries.get(hovered?.cell.it.id ?? focused.it.id)
  return (
    <div
      ref={wrapRef}
      className={[
        'relative flex flex-col gap-4 outline-none',
        twoColumns ? 'grid grid-cols-[repeat(2,minmax(0,1fr))] items-start gap-x-10 gap-y-6' : '',
      ].join(' ')}
      role={grid ? 'grid' : undefined}
      aria-label={ariaLabel}
      tabIndex={grid && flat.length ? 0 : undefined}
      onKeyDown={onKeyDown}
      onFocus={() => {
        setHasFocus(true)
        setTipClosed(false)
      }}
      onBlur={() => setHasFocus(false)}
      aria-activedescendant={activeId}
    >
      {laid.map((g, gi) => {
        const rows = Math.ceil(g.slotCount / cols) || 1
        const h = 2 * R + (rows - 1) * pitchY
        const svgW = Math.min(colWidth, cols * w + (rows > 1 ? w / 2 : 0))
        const count = overview?.data.total ?? g.items.length
        const bad =
          overview?.data.errors ?? g.items.filter((it) => kindOf(it.state) === 'err').length
        const warn =
          overview?.data.warnings ?? g.items.filter((it) => kindOf(it.state) === 'warn').length
        const summary = msg.common.hexGroupSummary(g.name, count, unit, bad + warn)
        return (
          <div
            key={g.key}
            role={grid ? 'rowgroup' : 'img'}
            aria-label={grid ? g.name : `${summary}${msg.common.hexUseTable}`}
          >
            <div className={s.groupHead}>
              <b>{g.name}</b>
              <span>
                {count} {unit}
              </span>
              {(bad > 0 || warn > 0) && <span>·</span>}
              {bad > 0 && (
                <span className="font-semibold text-destructive">
                  {badLabel ?? labels.err} {bad}
                </span>
              )}
              {warn > 0 && (
                <span className="font-semibold text-warning">
                  {warnLabel ?? labels.warn} {warn}
                </span>
              )}
            </div>
            {overview && (
              <p className="mb-2 text-13 text-muted-foreground">{grid ? t.hint : t.many}</p>
            )}
            <svg
              className={s.svg}
              width={svgW}
              height={h}
              role={grid ? 'row' : undefined}
              aria-hidden={!grid}
            >
              {g.cells.map(({ it, cx, cy }) => {
                const kind = kindOf(it.state)
                const dim = hidden.includes(it.state) || (!!onlyBad && !BAD.has(kind))
                const bucket = overview?.data.summaries.get(it.id)
                const isSel = bucket ? bucket.selected > 0 : selected?.has(it.id)
                const isFocus = grid && focused?.it.id === it.id && hasFocus
                const description = !grid
                  ? undefined
                  : bucket && overview
                    ? groupDescription(bucket, overview.names, unit)
                    : msg.common.hexCellLabel(
                        it.name,
                        labelOf(labels, it.state, `hex.${mode}`),
                        g.name,
                      )
                return (
                  <g
                    key={it.id}
                    id={cellId(it.id)}
                    role={grid ? 'gridcell' : undefined}
                    aria-label={description}
                    aria-selected={grid && !overview ? !!isSel : undefined}
                    onMouseEnter={(e) =>
                      setHover({ groupKey: g.key, id: it.id, anchor: e.currentTarget })
                    }
                    onMouseLeave={() => setHover(null)}
                    onClick={(e) => onCellClick(e, it)}
                  >
                    <Cell kind={kind} cx={cx} cy={cy} r={r} w={w} dim={dim} />
                    {isSel && (
                      <path
                        d={hexPath(cx, cy, r + 2.5, Math.max(1, w * 0.1))}
                        fill="none"
                        stroke={cssVar('primary')}
                        strokeWidth={2}
                        pointerEvents="none"
                      />
                    )}
                    {hovered && hovered.gi === gi && hovered.cell.it.id === it.id && (
                      <path
                        d={hexPath(cx, cy, r + 2, Math.max(1, w * 0.1))}
                        fill="none"
                        stroke={cssVar('muted-foreground')}
                        strokeWidth={1.5}
                        pointerEvents="none"
                      />
                    )}
                    {isFocus && (
                      <path
                        d={hexPath(cx, cy, r + 3, Math.max(1, w * 0.1))}
                        fill="none"
                        stroke={cssVar('ring')}
                        strokeWidth={2}
                        pointerEvents="none"
                      />
                    )}
                  </g>
                )
              })}
            </svg>
          </div>
        )
      })}
      {tip && anchor && <GroupTip anchor={anchor} item={tip} names={overview.names} unit={unit} />}
      {hovered &&
        !overview &&
        (() => {
          const { group: g, cell } = hovered
          const { it } = cell
          const svgs = wrapRef.current?.querySelectorAll('svg')
          const svgEl = svgs?.[hovered.gi]
          const host = wrapRef.current?.getBoundingClientRect()
          const box = svgEl?.getBoundingClientRect()
          if (!host || !box) return null
          const x = box.left - host.left + cell.cx
          const y = box.top - host.top + cell.cy
          const right = x + w + 248 < host.width
          const st = kinds[it.state]
          return (
            <div
              className={s.tip}
              style={{ left: right ? x + w * 0.8 : x - w * 0.8 - 248, top: Math.max(0, y - 20) }}
            >
              <div className="flex items-center gap-2 font-semibold">
                {it.name}
                {it.ip && (
                  <span className="ml-auto font-mono text-13 font-normal text-muted-foreground">
                    {it.ip}
                  </span>
                )}
              </div>
              <div className="mt-1.5">
                <StatusDot tone={st?.tone ?? 'neutral'}>
                  {mode === 'version' && it.version
                    ? it.version
                    : labelOf(labels, it.state, `hex.${mode}`)}
                </StatusDot>
              </div>
              {it.why && <div className="mt-0.5 text-13 text-foreground">{it.why}</div>}
              <div className="mt-0.5 text-13 text-muted-foreground">{g.name}</div>
              {hint && (
                <div className="mt-2 border-t pt-2 text-13 text-muted-foreground">{hint}</div>
              )}
            </div>
          )
        })()}
    </div>
  )
}

/** 卡片脚：总数和各异常状态的台数。 */
export function hexFootSummary(
  mode: HexMode,
  groups: HexGroup[],
  labels: Record<string, string>,
  unit: string,
): ReactNode {
  const counts: Record<string, number> = {}
  let total = 0
  for (const g of groups)
    for (const it of g.items) {
      counts[it.state] = (counts[it.state] ?? 0) + 1
      total += 1
    }
  const parts = MODES[mode]
    .filter(([k, kind]) => kind !== 'ok' && kind !== 'c1' && (counts[k] ?? 0) > 0)
    .map(([k]) => `${labelOf(labels, k, `hex.${mode}`)} ${counts[k]}`)
  return (
    <Fragment>
      {msg.common.totalOf(String(total), unit)}
      {parts.length ? `${msg.common.colon}${parts.join(msg.common.listSep)}` : ''}
    </Fragment>
  )
}
