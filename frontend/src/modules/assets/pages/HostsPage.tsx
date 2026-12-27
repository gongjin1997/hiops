// 主机资产（页面设计「主机资产」，主从模式）：左栏按业务拓扑或资源分组，右栏表格和蜂窝两种视图。
import { type Key, useEffect, useMemo, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { ChevronDown, Hexagon, List, Plus } from 'lucide-react'
import { splitHostList } from '@/domain/HostPicker/hosts'
import { useSheet } from '@/domain/Sheet/useSheet'
import { msg } from '@/i18n'
import {
  ActionMenu,
  Button,
  ConfirmProvider,
  DataTable,
  EmptyState,
  ErrorState,
  ForbiddenState,
  Hint,
  Loading,
  NoMatchState,
  PaneSection,
  Segmented,
  SplitPanel,
  Toolbar,
  type ToolbarProps,
} from '@/kit'
import { usePermissions } from '@/lib/auth'
import { envHref, normalizeEnvClass, useCurrentEnvironment, useRequiredEnvId } from '@/lib/env'
import { useListState } from '@/lib/list'
import { abnormal, useHealth } from '@/lib/overview/health'
import L from '@/lib/overview/summary.json'
import { enc } from '@/lib/request/client'
import { useNavigate, useSearchParams } from '@/lib/router'
import { statusOptions } from '@/lib/status'
import { assetKeys, type Host } from '../api'
import s from '../assets.module.css'
import { ALL } from '../assetTree'
import { useHostWriteAccess } from '../hostForms'
import { hostColumns } from '../hosts/columns'
import { EmptyEnvironment } from '../hosts/EmptyEnvironment'
import { HostDrawer } from '../hosts/HostDrawer'
import { HostHexView } from '../hosts/HostHexView'
import { useHostBatch } from '../hosts/useHostBatch'
import { useHostIntent } from '../hosts/useHostIntent'
import { levelKind, masterPlaces, masterValue } from '../places'
import { useNodeActions } from '../topology/useNodeActions'
import { AssetSidebar, useAssetTree } from '../sections/AssetSidebar'
import { EnrollDrawer } from '../sections/EnrollDrawer'
import { ReclassifyModal } from '../sections/ReclassifyModal'
import T from '../treeMessages.json'

const H = msg.assets.hosts
const SHEET = { path: '/hosts', label: H.sheet }

export function HostsPage() {
  const env = useRequiredEnvId()
  return <EnvironmentHosts key={env} env={env} />
}

function EnvironmentHosts({ env }: { env: string }) {
  const { env: environment } = useCurrentEnvironment()
  const navigate = useNavigate()
  const client = useQueryClient()
  const list = useListState({ filterKeys: ['channel', 'lifecycle', 'region', 'health'] })
  const canWrite = useHostWriteAccess(env)
  const canEnroll = usePermissions(env).has('node.agent:write')
  const production =
    normalizeEnvClass(environment?.class) === 'production' ? environment?.name || env : undefined

  const state = useAssetTree(env)
  const nodes = useNodeActions(state)
  const { hosts, topology, filtered: scoped } = state
  const master = state.canRead ? state.master.data : undefined
  const [params, setParams] = useSearchParams()
  const hex = params.get('view') === 'hex'
  const bad = list.filters.health === 'abnormal'
  const showHealth = hex || bad
  const health = useHealth(env, hosts.error ? undefined : hosts.data, showHealth)
  const { classify } = health
  const checking = showHealth && (health.loading || hosts.isFetching)

  const rows = useMemo(() => {
    const terms = splitHostList(list.q.toLowerCase())
    const { channel, lifecycle, region } = list.filters
    return scoped.filter((h) => {
      if (bad && !abnormal(classify(h).state)) return false
      if (channel && h.channelType !== channel) return false
      if (lifecycle && h.lifecycleStatus !== lifecycle) return false
      if (region && masterValue(master, h.regionId) !== masterValue(master, region)) return false
      return (
        !terms.length ||
        terms.some((t) => h.hostName.toLowerCase().includes(t) || h.address.includes(t))
      )
    })
  }, [scoped, list.q, list.filters, bad, classify, master])

  const [selected, setSelected] = useState<Key[]>([])
  useEffect(() => {
    if (!canWrite) setSelected([])
  }, [canWrite])
  // 批量操作只作用于看得见的勾选行：筛选藏起来的不算，筛选放开后仍是勾选的
  const picked = useMemo(() => rows.filter((h) => selected.includes(h.id)), [rows, selected])
  const refreshAll = () => void client.invalidateQueries({ queryKey: assetKeys.all(env) })

  const batch = useHostBatch({
    env,
    environment,
    picked,
    clear: (ids) => setSelected((prev) => prev.filter((k) => !ids.includes(String(k)))),
    master,
    topology: topology.data,
  })
  const intent = useHostIntent({
    env,
    hosts: hosts.data,
    readable: !hosts.error,
    canWrite,
    master,
    topology: topology.data,
  })
  const sheet = useSheet({
    env,
    source: SHEET,
    unit: H.unit,
    canImport: canWrite,
    onDone: refreshAll,
  })
  const [open, setOpen] = useState<'add' | 'enroll' | 'reclassify'>()

  const levels = useMemo(
    () => new Map((topology.data ?? []).map((n) => [n.id, levelKind(n.level)])),
    [topology.data],
  )
  const columns = hostColumns({
    env,
    canWrite,
    production,
    kindOfNode: (id) => levels.get(id) ?? 'other',
    start: intent.start,
  })

  const narrowed = list.filtered || state.key !== ALL
  const more = [
    ...sheet.menu(narrowed ? rows.map((h) => h.id) : undefined),
    canEnroll && { key: 'enroll', label: H.enroll, onClick: () => setOpen('enroll') },
    canWrite && { key: 'reclassify', label: H.reclassify, onClick: () => setOpen('reclassify') },
  ]
  const regions = masterPlaces(master, 'region')
  const toolbar: ToolbarProps = {
    search: { value: list.q, onChange: list.setQ, placeholder: H.search, width: 232 },
    filters: [
      {
        key: 'lifecycle',
        label: H.lifecycle,
        value: list.filters.lifecycle,
        onChange: (v) => list.setFilter('lifecycle', v),
        options: statusOptions('hostLifecycle'),
      },
      {
        key: 'channel',
        label: H.channel,
        value: list.filters.channel,
        onChange: (v) => list.setFilter('channel', v),
        options: Object.entries(msg.assets.channel).map(([value, label]) => ({ value, label })),
      },
      {
        key: 'health',
        label: L.health,
        value: list.filters.health,
        onChange: (v) => list.setFilter('health', v),
        options: [{ value: 'abnormal', label: L.bad }],
      },
      ...(regions.length
        ? [
            {
              key: 'region',
              label: H.region,
              value: list.filters.region,
              onChange: (v: string | undefined) => list.setFilter('region', v),
              options: regions,
            },
          ]
        : []),
    ],
    filtered: list.filtered,
    onReset: list.reset,
    updatedAt: hosts.dataUpdatedAt || undefined,
    onRefresh: () => {
      void hosts.refetch()
      health.refresh()
      void topology.refetch()
      if (state.canRead) void state.master.refetch()
    },
    refreshing: hosts.isFetching || state.query.isFetching || health.loading,
    tools: (
      <Segmented
        size="sm"
        aria-label={H.view}
        value={hex ? 'hex' : 'table'}
        onChange={(v) => {
          const next = new URLSearchParams(params)
          if (v === 'hex') next.set('view', v)
          else next.delete('view')
          setParams(next, { replace: true })
        }}
        options={[
          {
            value: 'table',
            icon: <List aria-hidden />,
            label: <span className="sr-only">{H.viewTable}</span>,
          },
          {
            value: 'hex',
            icon: <Hexagon aria-hidden />,
            label: <span className="sr-only">{H.viewHex}</span>,
          },
        ]}
      />
    ),
    actions: (
      <>
        <ActionMenu items={more}>
          <Button variant="outline">
            {H.more}
            <ChevronDown aria-hidden />
          </Button>
        </ActionMenu>
        {canWrite && (
          <Button onClick={() => setOpen('add')}>
            <Plus aria-hidden />
            {H.add}
          </Button>
        )}
      </>
    ),
  }

  function emptyState() {
    if (state.denied) return <ForbiddenState />
    if (hosts.isError)
      return <ErrorState error={hosts.error} onRetry={() => void hosts.refetch()} />
    if (state.query.isError)
      return <ErrorState error={state.query.error} onRetry={() => void state.query.refetch()} />
    if (!hosts.isSuccess || hosts.isFetching || state.query.isPending) return <Loading />
    if (state.missing)
      return (
        <EmptyState
          title={T.missing}
          action={
            <Button variant="outline" size="sm" onClick={() => state.select(ALL)}>
              {H.allHosts}
            </Button>
          }
        />
      )
    if (list.filtered) return <NoMatchState title={H.noMatch} onClear={list.reset} />
    if (state.key !== ALL) return <EmptyState title={msg.assets.topology.business.noHosts} />
    return <EmptyEnvironment env={env} onRetry={() => void hosts.refetch()} />
  }

  const uncertain = bad && scoped.some((h) => classify(h).state === 'unknown')
  const hint = showHealth && !health.loading && (uncertain || health.hint) && (
    <Hint>
      {uncertain && L.noHealth} {health.hint}
    </Hint>
  )
  // 筛选以后当前页可能超出范围，停在最后一页
  const page = Math.min(list.page, Math.max(1, Math.ceil(rows.length / list.pageSize)))

  return (
    <>
      <SplitPanel
        side={<AssetSidebar key={state.kind} state={state} nodes={nodes} />}
        phoneSideLabel={H.treeLabel}
      >
        {!hex && !checking && rows.length > 0 ? (
          <DataTable<Host>
            id="assets.hosts"
            variant="bare"
            toolbar={toolbar}
            notice={hint}
            rowKey={(r) => r.id}
            columns={columns}
            selection={
              canWrite
                ? {
                    selected: picked.map((h) => h.id),
                    onChange: setSelected,
                    unit: H.unit,
                    actions: [...batch.actions, sheet.batch(picked.map((h) => h.id))],
                  }
                : undefined
            }
            data={rows.slice((page - 1) * list.pageSize, page * list.pageSize)}
            total={rows.length}
            page={page}
            pageSize={list.pageSize}
            onPageChange={list.setPage}
            query={hosts}
            empty={{ title: H.emptyTitle }}
          />
        ) : (
          <div className="flex min-h-0 flex-1 flex-col">
            <Toolbar {...toolbar} />
            {hint && <div className={s.hintPad}>{hint}</div>}
            {checking ? (
              <PaneSection>
                <Loading />
              </PaneSection>
            ) : rows.length === 0 ? (
              emptyState()
            ) : (
              <HostHexView
                hosts={rows}
                classify={classify}
                onOpen={(id) => navigate(envHref(env, `assets/hosts/${enc(id)}`))}
              />
            )}
          </div>
        )}
      </SplitPanel>
      {canWrite && open === 'add' && (
        <ConfirmProvider>
          <HostDrawer
            env={env}
            master={master}
            topology={topology.data}
            onClose={() => setOpen(undefined)}
          />
        </ConfirmProvider>
      )}
      <EnrollDrawer env={env} open={open === 'enroll'} onClose={() => setOpen(undefined)} />
      <ReclassifyModal env={env} open={open === 'reclassify'} onClose={() => setOpen(undefined)} />
      {nodes.dialog}
      {intent.dialog}
      {batch.dialog}
      {sheet.dialog}
    </>
  )
}
