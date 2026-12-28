// 主机资产（页面设计「主机资产」，主从模式）：左栏按业务拓扑或资源分组，右栏表格和蜂窝两种视图。
import { type Key, useMemo, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { ChevronDown, Hexagon, List, Plus } from 'lucide-react'
import { matchesHost, splitHostList } from '@/domain/HostPicker/hosts'
import { useSheet } from '@/domain/Sheet/useSheet'
import { msg } from '@/i18n'
import {
  ActionMenu,
  Button,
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
import { envHref, useRequiredEnvId } from '@/lib/env'
import { useListState } from '@/lib/list'
import { abnormal, useHealth } from '@/lib/overview/health'
import L from '@/lib/overview/summary.json'
import { useMasterData } from '@/lib/query/config'
import { enc } from '@/lib/request/client'
import { useNavigate, useSearchParams } from '@/lib/router'
import { labelOptions, statusOptions } from '@/lib/status'
import { assetKeys, type Host } from '../api'
import s from '../assets.module.css'
import { ALL } from '../assetTree'
import { hostColumns } from '../hosts/columns'
import { EmptyEnvironment } from '../hosts/EmptyEnvironment'
import { HostHexView } from '../hosts/HostHexView'
import { useHostActions } from '../hosts/useHostActions'
import { regionPlaces } from '../places'
import { useNodeActions } from '../topology/useNodeActions'
import { AssetSidebar, useAssetTree } from '../sections/AssetSidebar'
import { EnrollDrawer } from '../sections/EnrollDrawer'
import { ReclassifyModal } from '../sections/ReclassifyModal'

const H = msg.assets.hosts
const SHEET = { path: '/hosts', label: H.sheet }

export function HostsPage() {
  const env = useRequiredEnvId()
  return <EnvironmentHosts key={env} env={env} />
}

function EnvironmentHosts({ env }: { env: string }) {
  const navigate = useNavigate()
  const client = useQueryClient()
  const list = useListState({ filterKeys: ['access', 'lifecycle', 'region', 'health'] })
  const perms = usePermissions(env)
  const canEnroll = perms.has('node.agent:write')
  const canReclassify = perms.has('cmdb.region:write')

  const state = useAssetTree(env)
  const nodes = useNodeActions(state)
  const { hosts, topology, filtered: scoped } = state
  const master = useMasterData(env, perms.has('config.item:read'))
  const [params, setParams] = useSearchParams()
  const hex = params.get('view') === 'hex'
  const bad = list.filters.health === 'abnormal'
  const showHealth = hex || bad
  const health = useHealth(env, hosts.error ? undefined : hosts.data, showHealth)
  const { classify } = health
  const checking = showHealth && (health.loading || hosts.isFetching)

  const rows = useMemo(() => {
    const terms = splitHostList(list.q)
    const { access, lifecycle, region } = list.filters
    return scoped.filter((h) => {
      if (bad && !abnormal(classify(h).state)) return false
      if (access && access !== (h.nodeId ? 'connected' : 'none')) return false
      if (lifecycle && h.lifecycleStatus !== lifecycle) return false
      if (region && h.regionId !== region) return false
      return matchesHost(h, terms)
    })
  }, [scoped, list.q, list.filters, bad, classify])

  const [selected, setSelected] = useState<Key[]>([])
  // 批量操作只作用于看得见的勾选行：筛选藏起来的不算，筛选放开后仍是勾选的
  const picked = useMemo(() => {
    if (!selected.length) return []
    const ids = new Set(selected)
    return rows.filter((h) => ids.has(h.id))
  }, [rows, selected])
  const refreshAll = () => void client.invalidateQueries({ queryKey: assetKeys.all(env) })

  const actions = useHostActions(env, (ids) =>
    setSelected((prev) => prev.filter((k) => !ids.includes(String(k)))),
  )
  const { canWrite } = actions
  const sheet = useSheet({
    env,
    source: SHEET,
    unit: H.unit,
    canImport: canWrite,
    onDone: refreshAll,
  })
  const [open, setOpen] = useState<'enroll' | 'reclassify'>()

  const columns = hostColumns({
    env,
    topology: topology.data,
    actions: canWrite || actions.canUse ? actions.of : undefined,
  })

  const narrowed = list.filtered || state.key !== ALL
  const more = [
    ...sheet.menu(narrowed ? rows.map((h) => h.id) : undefined),
    canEnroll && { key: 'enroll', label: H.enroll, onClick: () => setOpen('enroll') },
    canReclassify && {
      key: 'reclassify',
      label: H.reclassify,
      onClick: () => setOpen('reclassify'),
    },
  ]
  const regions = regionPlaces(master.data)
  const toolbar: ToolbarProps = {
    search: { value: list.q, onChange: list.setQ, placeholder: H.search, width: 232 },
    filters: [
      {
        key: 'lifecycle',
        label: H.cols.lifecycle,
        value: list.filters.lifecycle,
        onChange: (v) => list.setFilter('lifecycle', v),
        options: statusOptions('hostLifecycle'),
      },
      {
        key: 'access',
        label: H.cols.access,
        value: list.filters.access,
        onChange: (v) => list.setFilter('access', v),
        options: labelOptions(msg.assets.access),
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
              label: msg.assets.places.region,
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
      if (!state.denied) void master.refetch()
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
          <Button onClick={actions.add}>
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
          title={msg.assets.topology.missing}
          action={
            <Button variant="outline" size="sm" onClick={() => state.select(ALL)}>
              {H.allHosts}
            </Button>
          }
        />
      )
    if (list.filtered) return <NoMatchState title={H.noMatch} onClear={list.reset} />
    if (state.key !== ALL) return <EmptyState title={msg.assets.topology.business.noHosts} />
    return <EmptyEnvironment env={env} />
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
                    actions: [...actions.batch(picked), sheet.batch(picked.map((h) => h.id))],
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
                topology={topology.data}
                classify={classify}
                onOpen={(id) => navigate(envHref(env, `assets/hosts/${enc(id)}`))}
              />
            )}
          </div>
        )}
      </SplitPanel>
      <EnrollDrawer env={env} open={open === 'enroll'} onClose={() => setOpen(undefined)} />
      {canReclassify && open === 'reclassify' && (
        <ReclassifyModal env={env} onClose={() => setOpen(undefined)} />
      )}
      {nodes.dialog}
      {actions.dialog}
      {sheet.dialog}
    </>
  )
}
