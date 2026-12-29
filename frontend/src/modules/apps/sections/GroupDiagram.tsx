import { useEffect, useId, useRef, useState, type PointerEvent } from 'react'

import {
  Circle,
  CircleCheck,
  CircleX,
  Clock,
  Database,
  FileOutput,
  Hourglass,
  LoaderCircle,
  Maximize2,
  Minimize2,
  Minus,
  Package,
  Play,
  Plus,
  Scan,
  Square,
  Terminal,
} from 'lucide-react'
import { msg } from '@/i18n'
import { useElementWidth } from '@/lib/compat/useElementWidth'
import { labelOf, statusOf } from '@/lib/status'
import type { GraphColumn, GraphStep } from '../groupGraph'
import L from '../groupText.json'
import s from './groupDiagram.module.css'
import { Button, DataTable, Drawer, IconButton, LOADED, NameLink, Tooltip } from '@/kit'

const height = 40,
  line = 56,
  top = 120
const startY = (line - height) / 2,
  headerY = line + 10
const clamp = (scale: number) => Math.min(1.8, Math.max(0.6, scale))
const kind: Record<string, typeof Circle> = {
  startStep: Play,
  sleepStep: Clock,
  script: Terminal,
  sendFile: FileOutput,
  sqlTool: Database,
  containerDeploy: Package,
}
const state: Record<string, typeof Circle> = {
  running: LoaderCircle,
  succeeded: CircleCheck,
  failed: CircleX,
  cancelled: Square,
  timed_out: Hourglass,
}
const text = (step: GraphStep) =>
  step.status ? statusOf('execution', step.status).label : L.planned
const typeName = (step: GraphStep) => labelOf(L.types, step.type, 'apps.groupStepType')

type Position = { x: number; y: number; col: number; step: GraphStep }
function path(from: Position, to: Position, width: number, gutter: number) {
  const x = from.x + width / 2,
    y = from.y + height
  const dest = to.x + width / 2
  if (from.col === to.col && to.y === from.y + line) return 'M' + x + ' ' + y + 'V' + to.y
  // Route along the sides of the columns, including when one column is taller.
  const lane = from.x + (from.col > to.col ? -gutter / 2 : width + gutter / 2)
  return 'M' + x + ' ' + y + 'v8H' + lane + 'V' + (to.y - 8) + 'H' + dest + 'V' + to.y
}

interface Props {
  columns: GraphColumn[]
  selected?: string
  onSelect?: (memberIndex: number, id: string) => void
  live?: boolean
}

export function GroupDiagram({ columns, selected, onSelect, live }: Props) {
  const [active, setActive] = useState('')
  const [list, setList] = useState(false)
  const [scale, setScale] = useState(1)
  const [full, setFull] = useState(false)
  const marker = useId()
  const viewport = useRef<HTMLDivElement>(null)
  const root = useRef<HTMLDivElement>(null)
  const drag = useRef<{ x: number; y: number } | null>(null)
  const available = useElementWidth(root)
  // 窄抽屉优先排两列，给边框和竖滚动条留空间。列再多时允许横向滚动。
  const pitch =
    columns.length > 1 && available
      ? Math.min(216, Math.max(144, Math.floor((available - 18) / 2)))
      : 216
  const gutter = Math.round(pitch / 9)
  const width = pitch - 2 * gutter
  const w = Math.max(1, columns.length) * pitch
  const h = top + Math.max(1, ...columns.map((c) => c.steps.length)) * line + 8
  const points = columns.flatMap((c, col) =>
    c.steps.map((step, i) => ({
      step,
      col,
      x: col * pitch + gutter,
      y: top + i * line,
    })),
  )
  const byKey = new Map(points.map((p) => [p.step.key, p]))
  const focus = points.find((p) => p.step.id === (selected ?? active))
  const show = (p: Position) => {
    setActive(p.step.id)
    onSelect?.(p.col, p.step.id)
  }
  useEffect(() => {
    const box = viewport.current
    if (!box || list) return
    const wheel = (event: WheelEvent) => {
      if (!event.ctrlKey) return
      event.preventDefault()
      setScale((value) => clamp(value + (event.deltaY < 0 ? 0.1 : -0.1)))
    }
    box.addEventListener('wheel', wheel, { passive: false })
    return () => box.removeEventListener('wheel', wheel)
  }, [list])
  useEffect(() => {
    const changed = () => setFull(document.fullscreenElement === root.current)
    document.addEventListener('fullscreenchange', changed)
    return () => document.removeEventListener('fullscreenchange', changed)
  }, [])
  const startPan = (e: PointerEvent<HTMLDivElement>) => {
    if (e.button !== 0 || e.pointerType === 'touch' || (e.target as Element).closest('button'))
      return
    drag.current = {
      x: e.clientX + e.currentTarget.scrollLeft,
      y: e.clientY + e.currentTarget.scrollTop,
    }
    e.currentTarget.setPointerCapture(e.pointerId)
  }
  const fit = () => {
    if (viewport.current)
      setScale(clamp(Math.min(viewport.current.clientWidth / w, viewport.current.clientHeight / h)))
  }
  const FullIcon = full ? Minimize2 : Maximize2
  return (
    <div className={s.root} ref={root}>
      <div className="flex flex-wrap items-center gap-2 pb-2">
        <strong>{live ? L.live : L.preview}</strong>
        <Button variant="outline" size="sm" onClick={() => setList(!list)}>
          {list ? L.switchGraph : L.switchList}
        </Button>
        {!list && (
          <div className="ml-auto flex flex-wrap items-center gap-0.5 gap-2 text-13 tabular-nums">
            <IconButton
              label={L.zoomOut}
              icon={<Minus />}
              disabled={scale <= 0.6}
              onClick={() => setScale(clamp(scale - 0.1))}
            />
            <span>{Math.round(scale * 100)}%</span>
            <IconButton
              label={L.zoomIn}
              icon={<Plus />}
              disabled={scale >= 1.8}
              onClick={() => setScale(clamp(scale + 0.1))}
            />
            <IconButton label={L.fit} icon={<Scan />} onClick={fit} />
            {document.fullscreenEnabled && (
              <IconButton
                label={full ? L.exit : L.fullscreen}
                icon={<FullIcon />}
                onClick={() =>
                  void (full ? document.exitFullscreen() : root.current?.requestFullscreen())
                }
              />
            )}
          </div>
        )}
      </div>
      {columns.map(
        (c, i) =>
          c.error && (
            <div className="my-1 text-destructive" role="alert" key={i}>
              {c.label} · {c.error}
            </div>
          ),
      )}
      {list ? (
        <div className={s.viewport}>
          <DataTable<(typeof points)[number]>
            variant="inset"
            noFoot
            density="compact"
            ariaLabel={live ? L.live : L.title}
            query={LOADED}
            data={points}
            rowKey={(p) => p.col + ':' + p.step.key}
            empty={{ title: L.title }}
            columns={[
              {
                key: 'member',
                title: L.member,
                width: 180,
                render: (_, p) => (
                  <div className="flex flex-col">
                    <span>{columns[p.col].label}</span>
                    <span className="text-muted-foreground">{columns[p.col].source}</span>
                  </div>
                ),
              },
              {
                key: 'name',
                title: L.name,
                render: (_, p) => <NameLink onClick={() => show(p)}>{p.step.label}</NameLink>,
              },
              { key: 'type', title: L.type, width: 120, render: (_, p) => typeName(p.step) },
              { key: 'state', title: L.state, width: 120, render: (_, p) => text(p.step) },
              {
                key: 'before',
                title: L.before,
                render: (_, p) => p.step.deps.join(' · ') || msg.common.empty,
              },
            ]}
          />
        </div>
      ) : (
        <div className="relative min-w-0">
          <div
            className={s.viewport}
            ref={viewport}
            onPointerDown={startPan}
            onLostPointerCapture={() => {
              drag.current = null
            }}
            onPointerMove={(e) => {
              if (drag.current)
                e.currentTarget.scrollTo(drag.current.x - e.clientX, drag.current.y - e.clientY)
            }}
          >
            <div
              className={s.paper}
              style={{ width: w * scale, height: h * scale }}
              role="img"
              aria-label={[
                L.title,
                columns.length + L.memberCount,
                points.length + L.stepCount,
              ].join(' · ')}
            >
              <div
                className={s.scene}
                style={{ width: w, height: h, transform: 'scale(' + scale + ')' }}
              >
                <svg width={w} height={h} aria-hidden>
                  <defs>
                    <marker
                      id={marker}
                      markerWidth="6"
                      markerHeight="6"
                      refX="5"
                      refY="3"
                      orient="auto"
                      markerUnits="userSpaceOnUse"
                    >
                      <path d="M0 0L6 3L0 6Z" fill="currentColor" />
                    </marker>
                  </defs>
                  {columns.map(
                    (col, i) =>
                      !col.steps[0]?.deps.length && (
                        <path
                          key={i}
                          className={s.edge}
                          d={
                            'M' +
                            w / 2 +
                            ' ' +
                            (startY + height) +
                            'V' +
                            line +
                            'H' +
                            (i * pitch + pitch / 2) +
                            'V' +
                            headerY
                          }
                        />
                      ),
                  )}
                  {points.map((p, i) =>
                    p.step.deps.map((k, dep) => {
                      const source = byKey.get(k)
                      if (!source) return null
                      const cls = [
                        s.edge,
                        source.col !== p.col && s.sync,
                        (p === focus || source === focus) && s.chosen,
                        p.step.status === 'running' && s.running,
                      ]
                        .filter(Boolean)
                        .join(' ')
                      return (
                        <path
                          key={i + '-' + dep}
                          className={cls}
                          d={path(source, p, width, gutter)}
                          markerEnd={'url(#' + marker + ')'}
                        >
                          <title>{source.step.key + ' → ' + p.step.key}</title>
                        </path>
                      )
                    }),
                  )}
                </svg>
                <div
                  className={s.start}
                  style={{ left: (w - width) / 2, top: startY, width, height }}
                >
                  {L.start}
                </div>
                {columns.map((c, i) => (
                  <div
                    key={i}
                    className={s.header}
                    data-invalid={!!c.error}
                    style={{ left: i * pitch + gutter, top: headerY, width }}
                    title={c.error || c.source}
                  >
                    <strong>{c.label}</strong>
                    <small>{c.source}</small>
                  </div>
                ))}
                {points.map((p, i) => {
                  const st = p.step
                  const Icon = st.status ? (state[st.status] ?? Circle) : (kind[st.type] ?? Circle)
                  return (
                    <Tooltip key={i} content={[st.label, typeName(st), text(st)].join(' · ')}>
                      {/* eslint-disable-next-line hiops/no-raw-control -- 图上的节点按绝对坐标摆放，键盘操作走列表视图 */}
                      <button
                        type="button"
                        tabIndex={-1}
                        className={s.node}
                        data-active={p === focus}
                        data-status={columns[p.col].error ? 'failed' : st.status}
                        style={{ left: p.x, top: p.y, width, height }}
                        onClick={() => show(p)}
                      >
                        <Icon size={16} aria-hidden />
                        <span>{st.label}</span>
                      </button>
                    </Tooltip>
                  )
                })}
              </div>
            </div>
          </div>
          {points.length > 30 && (
            <svg aria-label={L.minimap} className={s.map} viewBox={'0 0 ' + w + ' ' + h}>
              {points.map((p, i) => (
                <rect
                  key={i}
                  x={p.x}
                  y={p.y}
                  width={width}
                  height={height}
                  className={p === focus ? s.here : undefined}
                  onClick={() => viewport.current?.scrollTo(p.x * scale, p.y * scale)}
                />
              ))}
            </svg>
          )}
        </div>
      )}
      <p className="mx-0 mb-0 mt-2 text-13 text-muted-foreground">
        {live ? L.runtimeHint : L.hint}
      </p>
      {!onSelect && (
        <Drawer
          open={!!focus}
          title={L.detail}
          onClose={() => setActive('')}
          container={full ? root.current : undefined}
        >
          {focus && (
            <dl className={s.fields}>
              <dt>{L.member}</dt>
              <dd>{columns[focus.col].label}</dd>
              <dt>{L.name}</dt>
              <dd>{focus.step.label}</dd>
              <dt>{L.key}</dt>
              <dd>{focus.step.key}</dd>
              <dt>{L.type}</dt>
              <dd>{typeName(focus.step)}</dd>
              <dt>{L.before}</dt>
              <dd>{focus.step.deps.join(' · ') || msg.common.empty}</dd>
            </dl>
          )}
        </Drawer>
      )}
    </div>
  )
}
