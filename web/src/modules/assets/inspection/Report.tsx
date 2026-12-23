// 按主机巡检的结果（docs/design/页面设计.md 7.15，D54）：统计卡一行（点一张即按它筛选）在结果卡片上面，不套在卡片里；
// 结果卡片是工具栏、进度和提示、表格或蜂窝图。单元格只有一行：IP 跟在主机名后面，主控名跟在通道后面。
import { useState, type ReactNode } from 'react'

import { useSearchParams } from '@/lib/router'
import { HexGrid, HexLegend, hexSizeFor } from '@/domain/Hex/HexGrid'
import { msg } from '@/i18n'
import { formatTime } from '@/lib/format'
import { downloadCsv } from '../util'
import { selectColumn } from './Picker'
import { channels, filterHosts, type Target } from './scope'
import {
  advice,
  categories,
  category,
  channelLabel,
  fileLabel,
  groupHosts,
  statistics,
  status,
  tone,
  type Category,
  type Row,
} from './results'
import L from './messages.json'
import s from '../assets.module.css'
import {
  Button,
  type Column,
  CopyText,
  DataTable,
  DescriptionList,
  FormDrawer,
  Hint,
  LOADED,
  Mono,
  NameLink,
  Panel,
  RowActionButton,
  Segmented,
  StatRow,
  StatTile,
  StatusDot,
  Switch,
  Tag,
  Time,
  Toolbar,
  type ToolbarProps,
} from '@/kit'

const C = msg.common
const labels = {
  ok: msg.status.check.passed,
  warn: msg.status.check.warning,
  err: msg.status.check.failed,
  idle: msg.status.check.unchecked,
}

export function exportRows(rows: Row[]) {
  downloadCsv(
    L.filename,
    [L.asset, L.host, L.address, L.channelName, L.minion, L.status, L.file, L.tip, L.checkedAt],
    rows.map((r) => [
      r.id,
      r.name,
      r.address,
      channelLabel(r),
      r.master?.minion,
      status(r),
      fileLabel(r),
      advice(r),
      r.checkedAt ? formatTime(r.checkedAt) : C.empty,
    ]),
  )
}

function Channel({ host }: { host: Target }) {
  return host.master ? (
    <span title={`Salt ${host.master.name}`}>
      <Tag>Salt</Tag>
      <Hint>{host.master.name}</Hint>
    </span>
  ) : (
    <Tag>{L.agent}</Tag>
  )
}

function Summary({
  rows,
  active,
  select,
}: {
  rows: Row[]
  active?: Category
  select: (key: Category) => void
}) {
  const { counts, agents, files, reasons } = statistics(rows)
  const detail = {
    ok: '',
    timeouts: [L.agent + ' ' + agents, 'Salt ' + (counts.timeouts - agents)].join(C.titleSep),
    registration: [...reasons].map(([key, n]) => key + ' ' + n).join(C.titleSep),
    different: L.fileCount + ' ' + files + ' ' + L.count,
  }
  return (
    <StatRow>
      {categories.map((key) => (
        <StatTile
          key={key}
          pressed={key === active}
          onClick={() => select(key)}
          value={counts[key]}
          label={
            <StatusDot
              tone={key === 'ok' ? 'success' : key === 'registration' ? 'warning' : 'error'}
            >
              {L[key]}
            </StatusDot>
          }
          sub={detail[key] || undefined}
        />
      ))}
    </StatRow>
  )
}

type ReportProps = {
  rows: Row[]
  busy: boolean
  recheck: (row: Row) => void
  /** 工具栏右端的页面级操作（登记概况、导出、主按钮） */
  actions?: ReactNode
  dispatch?: (row: Row) => ReactNode
  /** 工具栏下面的进度和提示 */
  progress?: ReactNode
  notices?: ReactNode
}
export function Report({ rows, busy, recheck, actions, progress, notices, dispatch }: ReportProps) {
  const [term, setTerm] = useState('')
  const [channel, setChannel] = useState<string>()
  const [onlyBad, setOnlyBad] = useState(true)
  const [selected, mark] = useState(new Set<string>())
  const [selectedOnly, limit] = useState(false)
  const [badFirst, prioritize] = useState(false)
  const [filter, setFilter] = useState<Category>()
  const [last, setLast] = useState<string>()
  const [opened, open] = useState<string>()
  const [page, setPage] = useState(1)
  const [size, setSize] = useState(20)
  const [params, setParams] = useSearchParams()
  const hidden = (params.get('hide') ?? '').split(',').filter(Boolean)
  const effectiveHidden = onlyBad && !hidden.includes('ok') ? [...hidden, 'ok'] : hidden
  function change(key: string, value: string) {
    const next = new URLSearchParams(params)
    if (value) next.set(key, value)
    else next.delete(key)
    setParams(next, { replace: true })
  }
  const scoped = filterHosts(
    selectedOnly && selected.size ? rows.filter((r) => selected.has(r.id)) : rows,
    term,
    channel,
  )
  const matched = scoped.filter((r) =>
    filter ? category(r) === filter : !onlyBad || category(r) !== 'ok',
  )
  const candidates = filter ? matched : scoped
  const hex = params.get('view') === 'hex' && candidates.length >= 20
  const { groups, counts } = groupHosts(candidates)
  const reviewed = !busy && last && rows.find((r) => r.id === last)
  const detail = opened && rows.find((r) => r.id === opened)
  const current = Math.min(page, Math.max(1, Math.ceil(matched.length / size)))
  const slice = matched.slice((current - 1) * size, current * size)
  function reset() {
    limit(false)
    setPage(1)
    setOnlyBad(false)
    setFilter(undefined)
    setChannel(undefined)
    setTerm('')
  }
  function select(key: Category) {
    limit(false)
    setPage(1)
    setTerm('')
    setChannel(undefined)
    setFilter(key === filter ? undefined : key)
    setOnlyBad(false)
  }
  function locate() {
    reset()
    limit(true)
    change('view', '')
  }
  function switchView(view: string) {
    if (view === 'table' && selected.size) {
      const index = matched.findIndex((r) => selected.has(r.id))
      if (index >= 0) setPage(Math.floor(index / size) + 1)
      else return locate()
    }
    change('view', view === 'hex' ? 'hex' : '')
  }
  function check(row: Row) {
    if (busy || !row.binding) return
    open(undefined)
    setLast(row.id)
    recheck(row)
  }

  const columns: Column<Row>[] = [
    selectColumn(slice, selected, mark),
    {
      key: 'name',
      title: L.host,
      ellipsis: true,
      render: (_, r) => (
        <span className={s.inspectionHost} title={`${r.name} ${r.address} · ${r.id}`}>
          <NameLink onClick={() => open(r.id)}>
            <span className="min-w-0 truncate">{r.name}</span>
          </NameLink>{' '}
          <Hint>
            <Mono>{r.address}</Mono>
          </Hint>
        </span>
      ),
    },
    {
      key: 'channel',
      width: 160,
      ellipsis: true,
      title: L.channelName,
      render: (_, r) => <Channel host={r} />,
    },
    {
      key: 'minion',
      title: L.minion,
      width: 124,
      ellipsis: true,
      render: (_, r) => r.master?.minion ?? C.empty,
    },
    {
      key: 'status',
      title: L.status,
      width: 116,
      render: (_, r) => <StatusDot tone={tone(r)}>{status(r)}</StatusDot>,
    },
    { key: 'file', title: L.file, width: 96, render: (_, r) => fileLabel(r) },
    {
      key: 'tip',
      title: L.tip,
      ellipsis: true,
      render: (_, r) => <span title={advice(r)}>{advice(r)}</span>,
    },
    {
      key: 'ops',
      title: L.action,
      width: dispatch ? 132 : 80,
      render: (_, r) => (
        <div className="flex gap-2">
          <RowActionButton
            action={
              busy || !r.binding
                ? {
                    key: 'recheck',
                    label: L.recheck,
                    onClick: () => check(r),
                    disabled: true,
                    disabledReason: r.blocked ?? '',
                  }
                : { key: 'recheck', label: L.recheck, onClick: () => check(r) }
            }
          />
          {!busy && dispatch?.(r)}
        </div>
      ),
    },
  ]
  const filtered = !!(term || channel || filter || onlyBad || selectedOnly)
  const toolbar: ToolbarProps = {
    search: {
      value: term,
      onChange: (v) => {
        setTerm(v)
        setPage(1)
      },
      placeholder: L.query,
    },
    filters: [
      {
        key: 'channel',
        label: L.channelName,
        options: channels(rows),
        value: channel,
        onChange: (k) => {
          setChannel(k)
          setPage(1)
        },
      },
    ],
    filtered,
    onReset: reset,
    tools: candidates.length >= 20 && (
      <Segmented
        size="sm"
        value={hex ? 'hex' : 'table'}
        options={[
          { value: 'table', label: msg.assets.hosts.viewTable },
          { value: 'hex', label: msg.assets.hosts.viewHex },
        ]}
        onChange={switchView}
      />
    ),
    actions,
    children: (
      <div className="flex items-center gap-1">
        <Switch
          size="sm"
          checked={onlyBad}
          aria-label={L.onlyBad}
          onChange={(v) => {
            setFilter(undefined)
            setOnlyBad(v)
            setPage(1)
          }}
        />
        {L.onlyBad}
      </div>
    ),
  }
  // 进度、复查结果、已选、提示：工具栏和表格之间，各占一行
  const head = (progress || reviewed || selected.size > 0 || notices) && (
    <div className="flex flex-col gap-2">
      {progress}
      {reviewed && (
        <div className="flex flex-wrap items-center gap-2" role="status">
          <strong title={reviewed.id}>
            {L.recheck} · {reviewed.name} · {reviewed.address}
          </strong>
          <StatusDot tone={tone(reviewed)}>{status(reviewed)}</StatusDot>
          {reviewed.master && (
            <Hint>
              {L.file} · {fileLabel(reviewed)}
            </Hint>
          )}
          <Button variant="outline" size="sm" onClick={() => open(reviewed.id)}>
            {L.detail}
          </Button>
        </div>
      )}
      {!!selected.size && (
        <div className="flex flex-wrap items-center gap-2">
          <Hint>{C.selected(String(selected.size), L.count)}</Hint>
          <Button variant="outline" size="sm" onClick={locate}>
            {L.showSelection}
          </Button>
          <Button
            variant="outline"
            size="sm"
            onClick={() => {
              mark(new Set())
              limit(false)
            }}
          >
            {C.clearSelection}
          </Button>
        </div>
      )}
      {notices}
    </div>
  )
  return (
    <>
      <Summary rows={rows} active={filter} select={select} />
      <Panel padding="none">
        {hex ? (
          <>
            <Toolbar {...toolbar} />
            <div className={s.hexBody}>
              {head}
              <div className="flex flex-wrap items-center gap-1">
                <Switch
                  size="sm"
                  checked={badFirst}
                  aria-label={L.badFirst}
                  onChange={prioritize}
                />
                {L.badFirst}
              </div>
              <HexLegend
                mode="check"
                counts={counts}
                labels={labels}
                hidden={effectiveHidden}
                onToggle={(key) => {
                  if (key === 'ok' && onlyBad) {
                    setOnlyBad(false)
                    if (hidden.includes('ok'))
                      change('hide', hidden.filter((k) => k !== 'ok').join(','))
                    return
                  }
                  change(
                    'hide',
                    (hidden.includes(key)
                      ? hidden.filter((k) => k !== key)
                      : [...hidden, key]
                    ).join(','),
                  )
                }}
              />
              {/* 点击远端格子时不让外框先滚回首格，键盘仍由蜂窝本身接收焦点。 */}
              <div
                onMouseDown={(e) => {
                  if (
                    e.button === 0 &&
                    e.target instanceof Element &&
                    e.target.closest('[role="gridcell"]')
                  )
                    e.preventDefault()
                }}
              >
                <HexGrid
                  mode="check"
                  badFirst={badFirst}
                  selected={selected}
                  onSelect={mark}
                  hint={C.hexHint}
                  groups={groups}
                  labels={labels}
                  hidden={effectiveHidden}
                  unit={L.count}
                  badLabel={labels.err}
                  warnLabel={labels.warn}
                  size={hexSizeFor(candidates.length)}
                  onOpen={(item) => open(item.id)}
                  ariaLabel={L.allTargets}
                />
              </div>
              <Hint>{C.totalOf(String(candidates.length), L.count)}</Hint>
            </div>
          </>
        ) : (
          <DataTable<Row>
            variant="bare"
            toolbar={toolbar}
            notice={head || undefined}
            ariaLabel={L.allTargets}
            columns={columns}
            rowKey={(r) => r.id}
            query={LOADED}
            data={slice}
            total={matched.length}
            page={current}
            pageSize={size}
            onPageChange={(next, nextSize) => {
              setPage(next)
              setSize(nextSize)
            }}
            empty={{ title: onlyBad && scoped.length ? L.noProblems : L.noMatch }}
          />
        )}
      </Panel>
      {detail && (
        <FormDrawer
          open
          readOnly
          title={detail.name}
          size={480}
          onClose={() => open(undefined)}
          onSubmit={() => open(undefined)}
          extraFooter={
            <Button disabled={busy || !detail.binding} onClick={() => check(detail)}>
              {L.recheck}
            </Button>
          }
        >
          <DescriptionList
            columns={1}
            items={[
              { label: L.asset, value: <CopyText value={detail.id} /> },
              ...(detail.nodeId
                ? [{ label: L.nodeId, value: <CopyText value={detail.nodeId} /> }]
                : []),
              { label: L.address, value: <Mono>{detail.address}</Mono> },
              { label: L.channelName, value: <Channel host={detail} /> },
              { label: L.minion, value: detail.master?.minion ?? C.empty },
              {
                label: L.status,
                value: <StatusDot tone={tone(detail)}>{status(detail)}</StatusDot>,
              },
              { label: L.file, value: fileLabel(detail) },
              { label: L.tip, value: advice(detail) },
              { label: L.checkedAt, value: <Time value={detail.checkedAt} /> },
            ]}
          />
        </FormDrawer>
      )}
    </>
  )
}
