// 选择主机的抽屉（页面设计「主机资产」）：按名称、通道、业务节点、动态分组筛选，筛出来的可以一次全选；
// 也可以粘贴一串 IP。选择跨页、跨筛选保留。已退役的主机不能选。
import { useMemo, useState } from 'react'
import { ClipboardList } from 'lucide-react'
import { msg } from '@/i18n'
import {
  Button,
  Checkbox,
  type Column,
  DataTable,
  Digits,
  FilterSelect,
  FormDrawer,
  Hint,
  SearchInput,
  Textarea,
} from '@/kit'
import { type Host, useDynamicGroups, useGroupMembers } from '@/lib/query/hosts'
import { AgentState } from './AgentState'
import {
  indexHosts,
  type HostIndex,
  keyOf,
  matchesHost,
  splitHostList,
  type ValueKey,
} from './hosts'

const T = msg.assets.hostPicker

interface Filters {
  q: string
  access?: string
  group?: string
  node?: string
}
const NO_FILTER: Filters = { q: '', access: undefined, group: undefined, node: undefined }

export function PickerDrawer({
  env,
  hosts,
  byKey,
  query,
  initial,
  valueKey,
  requireAgent,
  onCancel,
  onConfirm,
}: {
  env: string
  hosts: Host[]
  byKey: HostIndex
  query: { isLoading: boolean; isFetching: boolean; error: unknown; refetch: () => unknown }
  initial: string[]
  valueKey: ValueKey
  requireAgent?: boolean
  onCancel: () => void
  onConfirm: (v: string[]) => void
}) {
  const [selected, setSelected] = useState<string[]>(() => [...new Set(initial)])
  const [filters, setFilters] = useState(NO_FILTER)
  const [page, setPage] = useState(1)
  const [pageSize, setPageSize] = useState(20)
  const [pasteOpen, setPasteOpen] = useState(false)
  const [paste, setPaste] = useState('')
  const [pasteResult, setPasteResult] = useState<{
    matched: number
    missing: string[]
    ambiguous: string[]
  }>()
  // 分组读不到不妨碍选主机，只是少一个筛选
  const groups = useDynamicGroups(env)
  const nodes = useMemo(
    () => [...new Set(hosts.map((h) => h.topologyNodeName ?? '').filter(Boolean))].sort(),
    [hosts],
  )

  const { q, access, group, node } = filters
  const members = useGroupMembers(env, group)
  const narrowed = !!(q.trim() || access || group || node)
  const filter = (next: Partial<Filters>) => {
    setFilters((cur) => ({ ...cur, ...next }))
    setPage(1)
  }
  const usable = (h: Host) =>
    byKey.get(keyOf(h, valueKey))?.id === h.id && (!requireAgent || (!!h.nodeId && !h.nodeDisabled))
  const unavailable =
    query.isLoading || query.error
      ? []
      : selected.filter((key) => {
          const host = byKey.get(key)
          return !host || !usable(host)
        })

  const selectionError =
    selected.length > 0 && query.error
      ? T.checkFailed
      : selected.length > 0 && query.isLoading
        ? msg.common.loading
        : unavailable.length
          ? T.unavailable
          : undefined

  const matched = useMemo(() => {
    const terms = splitHostList(q.toLowerCase())
    const inGroup = group && new Set(members.data?.map((h) => h.id))
    return hosts.filter((h) => {
      if (access && (h.nodeId ? 'connected' : 'none') !== access) return false
      if (node && h.topologyNodeName !== node) return false
      if (inGroup && !inGroup.has(h.id)) return false
      return matchesHost(h, terms)
    })
  }, [hosts, q, access, group, node, members.data])

  const picked = new Set(selected)
  const add = (keys: string[]) => setSelected((cur) => [...new Set([...cur, ...keys])])
  const drop = (keys: string[]) => {
    const gone = new Set(keys)
    setSelected((cur) => cur.filter((k) => !gone.has(k)))
  }
  const toggle = (keys: string[], on: boolean) => (on ? add(keys) : drop(keys))
  const keys = (rows: Host[]) => rows.filter(usable).map((h) => keyOf(h, valueKey))

  const rows = matched.slice((page - 1) * pageSize, page * pageSize)
  const onPage = keys(rows)
  const allOnPage = onPage.length > 0 && onPage.every((k) => picked.has(k))
  const found = keys(matched)
  const left = found.filter((k) => !picked.has(k)).length

  const applyPaste = () => {
    const references = indexHosts(hosts, 'paste')
    const hits = new Set<string>()
    const missing: string[] = []
    const ambiguous: string[] = []
    for (const text of splitHostList(paste)) {
      const host = references.get(text)
      if (host === null || (host && byKey.get(keyOf(host, valueKey)) === null)) ambiguous.push(text)
      else if (host && usable(host)) hits.add(keyOf(host, valueKey))
      else missing.push(text)
    }
    add([...hits])
    setPasteResult({ matched: hits.size, missing, ambiguous })
  }

  const note = (h: Host) => {
    if (h.lifecycleStatus === 'retired') return T.retired
    if (byKey.get(keyOf(h, valueKey)) === null) return T.duplicate
    if (!usable(h)) return T.cannotPick
    return h.lifecycleStatus === 'maintenance' ? T.maintenance : msg.common.empty
  }

  // 勾选列自己画：选择跨页保留，也不需要表格的批量操作条
  const columns: Column<Host>[] = [
    {
      key: 'pick',
      selection: true,
      width: 48,
      title: (
        <Checkbox
          checked={allOnPage}
          indeterminate={!allOnPage && onPage.some((k) => picked.has(k))}
          disabled={!onPage.length}
          onChange={(on) => toggle(onPage, on)}
          aria-label={T.selectPage}
        />
      ),
      render: (_, h) => (
        <Checkbox
          checked={usable(h) && picked.has(keyOf(h, valueKey))}
          disabled={!usable(h)}
          onChange={(on) => toggle([keyOf(h, valueKey)], on)}
          aria-label={T.selectOne(h.hostName)}
        />
      ),
    },
    {
      key: 'name',
      title: T.cols.name,
      ellipsis: true,
      render: (_, h) => <span className="font-semibold">{h.hostName}</span>,
    },
    {
      key: 'ip',
      title: T.cols.ip,
      width: 152,
      ellipsis: true,
      render: (_, h) => <Digits>{h.address}</Digits>,
    },
    {
      key: 'node',
      title: T.cols.node,
      width: 144,
      ellipsis: true,
      render: (_, h) => h.topologyNodeName || msg.common.empty,
    },
    {
      key: 'access',
      phone: 'corner',
      title: T.access,
      width: 108,
      render: (_, h) => <AgentState host={h} />,
    },
    // 这一页都能选时，说明一列全是“—”，不占地方
    ...(rows.some((h) => note(h) !== msg.common.empty)
      ? [
          {
            key: 'note',
            optional: true,
            title: T.cols.note,
            width: 88,
            render: (_: unknown, h: Host) => note(h),
          },
        ]
      : []),
  ]

  return (
    <FormDrawer
      open
      title={T.title}
      onClose={onCancel}
      onSubmit={() => {
        if (!selectionError) onConfirm(selected)
      }}
      error={selectionError}
      submitText={msg.common.ok}
      dirty={false}
      extraFooter={
        <>
          <span className="mr-auto text-muted-foreground">{T.selectedCount(selected.length)}</span>
          {unavailable.length > 0 && (
            <Button variant="ghost" onClick={() => drop(unavailable)}>
              {T.removeUnavailable(unavailable.length)}
            </Button>
          )}
        </>
      }
    >
      <div className="flex h-full min-h-0 flex-col gap-3">
        <div className="flex flex-wrap items-center gap-2">
          <SearchInput
            value={q}
            onChange={(v) => filter({ q: v })}
            placeholder={T.search}
            width={200}
          />
          {!!groups.data?.length && (
            <FilterSelect
              label={T.group}
              value={group}
              onChange={(v) => filter({ group: v })}
              options={groups.data.map((g) => ({ value: g.id, label: g.name }))}
            />
          )}
          {nodes.length > 1 && (
            <FilterSelect
              label={T.cols.node}
              value={node}
              onChange={(v) => filter({ node: v })}
              options={nodes.map((name) => ({ value: name, label: name }))}
            />
          )}
          <FilterSelect
            label={T.access}
            value={access}
            onChange={(v) => filter({ access: v })}
            options={[
              { value: 'connected', label: msg.assets.access.connected },
              { value: 'none', label: msg.assets.access.none },
            ]}
          />
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <Button variant="outline" size="sm" onClick={() => setPasteOpen((v) => !v)}>
            <ClipboardList aria-hidden />
            {T.paste}
          </Button>
          {narrowed && left > 0 && (
            <Button variant="outline" size="sm" onClick={() => add(found)}>
              {T.pickFound(found.length)}
            </Button>
          )}
          {selected.length > 0 && (
            <Button variant="ghost" size="sm" onClick={() => setSelected([])}>
              {T.clearAll}
            </Button>
          )}
          {requireAgent && <Hint>{T.agentOnlyNote}</Hint>}
        </div>
        {pasteOpen && (
          <div className="flex flex-col gap-2 rounded-md bg-well p-3">
            <Textarea
              value={paste}
              onChange={(e) => {
                setPaste(e.target.value)
                setPasteResult(undefined)
              }}
              placeholder={T.pastePlaceholder}
              autoResize={{ minRows: 3, maxRows: 6 }}
              aria-label={T.paste}
            />
            <div className="flex flex-wrap items-center gap-3">
              <Button variant="outline" onClick={applyPaste} disabled={!paste.trim()}>
                {T.pasteApply}
              </Button>
              {pasteResult && (
                <span className="min-w-0 break-all text-13 text-muted-foreground">
                  {T.pasteMatched(pasteResult.matched)}
                  {pasteResult.missing.length > 0 &&
                    T.pasteMissing(
                      pasteResult.missing.length,
                      pasteResult.missing.slice(0, 5).join(msg.common.listSep),
                    )}
                  {pasteResult.ambiguous.length > 0 &&
                    T.pasteAmbiguous(
                      pasteResult.ambiguous.length,
                      pasteResult.ambiguous.slice(0, 5).join(msg.common.listSep),
                    )}
                </span>
              )}
            </div>
          </div>
        )}
        <DataTable<Host>
          columns={columns}
          rowKey={(h) => h.id}
          data={rows}
          query={group && (members.isLoading || members.error) ? members : query}
          total={matched.length}
          page={page}
          pageSize={pageSize}
          onPageChange={(p, size) => {
            setPage(p)
            setPageSize(size)
          }}
          variant="inset"
          density="compact"
          empty={{ title: T.empty, description: T.emptyDesc }}
          noMatch={narrowed && { title: T.noMatch, onClear: () => filter(NO_FILTER) }}
          ariaLabel={T.title}
        />
      </div>
    </FormDrawer>
  )
}
