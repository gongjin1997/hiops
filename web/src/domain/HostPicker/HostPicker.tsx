// 主机选择（DESIGN.md「输入与选择」“大量对象不用下拉”、页面设计「主机资产」文件分发、8.1 选择主机）：字段显示已选主机的标签和“选择主机”按钮，和 ObjectPicker 一个样子；
// 点开选择抽屉（宽 720）：顶部筛选，中间可分页、可多选的表格，底部“已选 12 台”和“取消、确定”；支持粘贴 IP 列表批量选中，
// 每台主机显示执行通道。已退役的主机不能选（页面设计「主机资产」）。
// 数据来自 GET /api/v1/environments/{env}/hosts（主机资产，平台里唯一的主机身份）。
import { useMemo, useState } from 'react'

import { useQuery } from '@tanstack/react-query'
import { ClipboardList } from 'lucide-react'
import { msg } from '@/i18n'
import { itemsOf } from '@/lib/request/client'
import {
  Button,
  Checkbox,
  type Column,
  DataTable,
  FilterSelect,
  FormDrawer,
  Mono,
  Notice,
  SearchInput,
  StatusDot,
  Tag,
  Textarea,
} from '@/kit'
import { hostListQuery } from '@/lib/query/hosts'

const T = msg.assets.hostPicker

/** 选择器需要的主机字段（与主机资产接口一致的子集）。 */
export interface PickerHost {
  id: string
  hostName: string
  address: string
  channelType: string
  goNodeOnline: boolean
  goNodeId?: string
  saltMinionId?: string
  lifecycleStatus: string
}

/** 执行通道：每条通道一个状态点加名称（在线、离线、状态未知）；都没有时写“未接入”。 */
export function ChannelTags({
  host,
}: {
  host: Pick<PickerHost, 'channelType' | 'goNodeOnline' | 'goNodeId' | 'saltMinionId'>
}) {
  const agent = !!host.goNodeId || host.channelType === 'agent'
  const salt = !!host.saltMinionId || host.channelType === 'salt'
  if (!agent && !salt) return <span className="text-muted-foreground">{T.channelNone}</span>
  return (
    <span className="inline-flex flex-wrap gap-x-3 gap-y-1">
      {agent && (
        <span title={host.goNodeOnline ? T.agentOnline : T.agentOffline}>
          <StatusDot tone={host.goNodeOnline ? 'success' : 'error'}>{T.agent}</StatusDot>
        </span>
      )}
      {salt && (
        <span title={T.saltUnknown}>
          <StatusDot tone="neutral">{T.salt}</StatusDot>
        </span>
      )}
    </span>
  )
}

/** 本环境的主机资产（与资产管理的主机列表共用缓存）。 */
function useEnvHosts(env: string, enabled: boolean) {
  return useQuery({
    ...hostListQuery<PickerHost>(env),
    select: (d) => itemsOf(d),
    enabled: enabled && !!env,
  })
}

/**
 * 已选目标主机的清单（整页表单的摘要栏用）：主机名、IP、执行通道和在线状态。
 * 顶上一行写“共 N 台，M 台在线”；有离线或找不到的主机时用警示色，执行前就能看见。
 */
export function TargetHostList({
  env,
  value,
  valueKey = 'id',
  max = 8,
}: {
  env: string
  value: string[]
  valueKey?: 'id' | 'hostName'
  max?: number
}) {
  const hosts = useEnvHosts(env, value.length > 0)
  const byKey = useMemo(
    () => new Map((hosts.data ?? []).map((h) => [valueKey === 'id' ? h.id : h.hostName, h])),
    [hosts.data, valueKey],
  )
  if (value.length === 0) return <span className="text-13 text-muted-foreground">{T.noTarget}</span>
  const rows = value.map((v) => ({ key: v, host: byKey.get(v) }))
  const online = rows.filter((r) => r.host?.goNodeOnline).length
  return (
    <div className="flex min-w-0 flex-col gap-1.5">
      <span
        className={online < rows.length ? 'text-13 text-warning' : 'text-13 text-muted-foreground'}
      >
        {T.targetSummary(rows.length, online)}
      </span>
      {rows.slice(0, max).map(({ key, host }) => (
        <div key={key} className="flex min-w-0 items-center gap-2 text-13">
          <span className="min-w-0 truncate font-semibold">{host?.hostName ?? key}</span>
          {host?.address && <Mono>{host.address}</Mono>}
          <span className="ml-auto flex-none">
            {host ? (
              <ChannelTags host={host} />
            ) : (
              <span className="text-muted-foreground">{T.unknownHost}</span>
            )}
          </span>
        </div>
      ))}
      {rows.length > max && (
        <span className="text-muted-foreground">{T.moreHosts(rows.length - max)}</span>
      )}
    </div>
  )
}

/** 把粘贴的文本拆成主机名或 IP 列表（空白、逗号、分号分隔）。 */
export function splitHostList(text: string): string[] {
  return [
    ...new Set(
      text
        .split(/[\s,;，；]+/)
        .map((t) => t.trim())
        .filter(Boolean),
    ),
  ]
}

export interface HostPickerProps {
  env: string
  /** 已选主机：按 valueKey 取主机的编号或主机名 */
  value: string[]
  onChange: (value: string[]) => void
  /** 值用主机编号（默认）还是主机名（执行通道按节点名称寻址的作业用主机名） */
  valueKey?: 'id' | 'hostName'
  /** 只能选有 Go Agent 通道的主机（运维作业经 Go Agent 执行） */
  requireAgent?: boolean
  disabled?: boolean
  /** 表单校验失败时的状态 */
  status?: 'error'
  id?: string
}

const VISIBLE_TAGS = 8

export function HostPicker({
  env,
  value,
  onChange,
  valueKey = 'id',
  requireAgent,
  disabled,
  status,
  id,
}: HostPickerProps) {
  const [open, setOpen] = useState(false)
  const hosts = useEnvHosts(env, true)
  const byKey = useMemo(
    () => new Map((hosts.data ?? []).map((h) => [valueKey === 'id' ? h.id : h.hostName, h])),
    [hosts.data, valueKey],
  )
  const shown = value.slice(0, VISIBLE_TAGS)
  const rest = value.length - shown.length

  return (
    <div className="flex min-h-8 flex-wrap items-center gap-2" id={id}>
      {shown.map((v) => {
        const h = byKey.get(v)
        return (
          <Tag
            key={v}
            title={h?.address}
            removeLabel={T.removeOne(h?.hostName ?? v)}
            onRemove={disabled ? undefined : () => onChange(value.filter((x) => x !== v))}
          >
            {h?.hostName ?? v}
          </Tag>
        )
      })}
      {rest > 0 && <span className="text-muted-foreground">{T.moreCount(rest)}</span>}
      <Button
        variant={status === 'error' ? 'destructive-outline' : 'outline'}
        onClick={() => setOpen(true)}
        disabled={disabled}
      >
        {value.length ? T.change : T.choose}
      </Button>
      {value.length > 1 && !disabled && (
        <Button variant="ghost" onClick={() => onChange([])}>
          {T.clearAll}
        </Button>
      )}
      {open && (
        <PickerDrawer
          hosts={hosts.data ?? []}
          query={hosts}
          initial={value}
          valueKey={valueKey}
          requireAgent={requireAgent}
          onCancel={() => setOpen(false)}
          onConfirm={(v) => {
            onChange(v)
            setOpen(false)
          }}
        />
      )}
    </div>
  )
}

function PickerDrawer({
  hosts,
  query,
  initial,
  valueKey,
  requireAgent,
  onCancel,
  onConfirm,
}: {
  hosts: PickerHost[]
  query: { isLoading: boolean; isFetching: boolean; error: unknown; refetch: () => unknown }
  initial: string[]
  valueKey: 'id' | 'hostName'
  requireAgent?: boolean
  onCancel: () => void
  onConfirm: (v: string[]) => void
}) {
  const keyOf = (h: PickerHost) => (valueKey === 'id' ? h.id : h.hostName)
  const [selected, setSelected] = useState<string[]>(initial)
  const [q, setQ] = useState('')
  const [channel, setChannel] = useState<string | undefined>()
  const [page, setPage] = useState(1)
  const [pageSize, setPageSize] = useState(20)
  const [pasteOpen, setPasteOpen] = useState(false)
  const [paste, setPaste] = useState('')
  const [pasteResult, setPasteResult] = useState<{ matched: number; missing: string[] } | null>(
    null,
  )

  const unusable = (h: PickerHost) =>
    h.lifecycleStatus === 'retired' ||
    (!!requireAgent && !(h.goNodeId || h.channelType === 'agent'))

  const filtered = useMemo(() => {
    const terms = splitHostList(q.toLowerCase())
    return hosts.filter((h) => {
      if (channel && h.channelType !== channel) return false
      if (!terms.length) return true
      const name = h.hostName.toLowerCase()
      return terms.some((t) => name.includes(t) || h.address.includes(t))
    })
  }, [hosts, q, channel])
  const pageRows = filtered.slice((page - 1) * pageSize, page * pageSize)

  const applyPaste = () => {
    const list = splitHostList(paste)
    const add: string[] = []
    const missing: string[] = []
    for (const t of list) {
      const h = hosts.find((x) => x.address === t || x.hostName === t)
      if (h && !unusable(h)) add.push(keyOf(h))
      else missing.push(t)
    }
    setSelected((cur) => [...new Set([...cur, ...add])])
    setPasteResult({ matched: add.length, missing })
  }

  // 勾选列自己画：选择跨页保留，也不需要表格的批量操作条
  const picked = new Set(selected)
  const usableOnPage = pageRows.filter((h) => !unusable(h)).map(keyOf)
  const allOnPage = usableOnPage.length > 0 && usableOnPage.every((k) => picked.has(k))
  const someOnPage = usableOnPage.some((k) => picked.has(k))
  const toggle = (k: string, on: boolean) =>
    setSelected((cur) => (on ? [...new Set([...cur, k])] : cur.filter((x) => x !== k)))
  const togglePage = (on: boolean) =>
    setSelected((cur) =>
      on ? [...new Set([...cur, ...usableOnPage])] : cur.filter((x) => !usableOnPage.includes(x)),
    )

  const columns: Column<PickerHost>[] = [
    {
      key: 'pick',
      selection: true,
      width: 48,
      title: (
        <Checkbox
          checked={allOnPage}
          indeterminate={!allOnPage && someOnPage}
          disabled={!usableOnPage.length}
          onChange={(next) => togglePage(next)}
          aria-label={T.selectPage}
        />
      ),
      render: (_, h) => (
        <Checkbox
          checked={picked.has(keyOf(h))}
          disabled={unusable(h)}
          onChange={(next) => toggle(keyOf(h), next)}
          aria-label={T.selectOne(h.hostName)}
        />
      ),
    },
    {
      key: 'name',
      title: T.cols.name,
      render: (_, h) => <span className="font-semibold">{h.hostName}</span>,
    },
    { key: 'ip', title: T.cols.ip, render: (_, h) => <Mono>{h.address}</Mono> },
    { key: 'channel', title: T.cols.channel, render: (_, h) => <ChannelTags host={h} /> },
    {
      key: 'note',
      title: T.cols.note,
      render: (_, h) =>
        h.lifecycleStatus === 'retired' ? T.retired : unusable(h) ? T.noAgent : msg.common.empty,
    },
  ]

  return (
    <FormDrawer
      open
      title={T.title}
      onClose={onCancel}
      onSubmit={() => onConfirm(selected)}
      submitText={msg.common.ok}
      dirty={false}
      extraFooter={
        <span className="mr-auto text-muted-foreground">{T.selectedCount(selected.length)}</span>
      }
    >
      <div className="flex h-full min-h-0 flex-col gap-3">
        <div className="flex flex-wrap items-center gap-2">
          <SearchInput
            value={q}
            onChange={(v) => {
              setQ(v)
              setPage(1)
            }}
            placeholder={T.search}
            width={240}
          />
          <FilterSelect
            label={T.channel}
            value={channel}
            onChange={(v) => {
              setChannel(v)
              setPage(1)
            }}
            options={[
              { value: 'agent', label: T.agent },
              { value: 'salt', label: T.salt },
              { value: 'none', label: T.channelNone },
            ]}
          />
          <span className="flex-auto" />
          <Button variant="outline" onClick={() => setPasteOpen((v) => !v)}>
            <ClipboardList aria-hidden />
            {T.paste}
          </Button>
        </div>
        {pasteOpen && (
          <div className="flex flex-col gap-2 rounded-md bg-muted p-3">
            <Textarea
              value={paste}
              onChange={(e) => setPaste(e.target.value)}
              placeholder={T.pastePlaceholder}
              autoResize={{ minRows: 3, maxRows: 6 }}
              aria-label={T.paste}
            />
            <div className="flex items-center gap-3">
              <Button variant="outline" onClick={applyPaste} disabled={!paste.trim()}>
                {T.pasteApply}
              </Button>
              {pasteResult && (
                <span className="text-13 text-muted-foreground">
                  {T.pasteMatched(pasteResult.matched)}
                  {pasteResult.missing.length > 0 &&
                    T.pasteMissing(
                      pasteResult.missing.length,
                      pasteResult.missing.slice(0, 5).join(msg.common.listSep),
                    )}
                </span>
              )}
            </div>
          </div>
        )}
        {requireAgent && <Notice type="info">{T.agentOnlyNote}</Notice>}
        <DataTable<PickerHost>
          columns={columns}
          rowKey={keyOf}
          data={pageRows}
          query={query}
          total={filtered.length}
          page={page}
          pageSize={pageSize}
          onPageChange={(p, ps) => {
            setPage(p)
            setPageSize(ps)
          }}
          variant="inset"
          density="compact"
          empty={{ title: T.empty, description: T.emptyDesc }}
          noMatch={
            q || channel
              ? {
                  title: T.noMatch,
                  onClear: () => {
                    setQ('')
                    setChannel(undefined)
                  },
                }
              : false
          }
          ariaLabel={T.title}
        />
      </div>
    </FormDrawer>
  )
}
