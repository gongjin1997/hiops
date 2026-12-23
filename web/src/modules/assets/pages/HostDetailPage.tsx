// 主机详情（docs/design/页面设计.md 7.6、7.13，P3）：左栏对象面板 + 6 分区导航（概览、软件与服务、进程、执行记录、使用登记、变更历史）。
// 执行通道并进概览（D53），旧地址 hosts/:id/channels 回到概览。
import { useMemo, useState } from 'react'
import { Navigate, useNavigate, useParams } from '@/lib/router'

import { msg } from '@/i18n'
import { ChannelTags } from '@/domain/HostPicker/HostPicker'
import { HostActionModal, useHostWriteAccess, type HostAction } from '../hostForms'
import M from '../hostMessages.json'
import { useNavigation, usePermissions } from '@/lib/auth'
import { envHref, useRequiredEnvId } from '@/lib/env'
import { formatActorName } from '@/lib/format'
import { usePageCrumbs } from '@/lib/page/meta'
import { useAction } from '@/lib/query/action'
import { enc } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import { formatAuditAction } from '@/lib/audit/format'
import { labelOf, statusOf } from '@/lib/status'
import {
  agentStatus,
  assetKeys,
  rotateNode,
  submitServiceOperation,
  useAgentNodes,
  useExecutionsFor,
  useHost,
  useHostRequests,
  useHostServices,
  useObjectHistory,
  useProcesses,
  useSaltBindings,
  useServiceOperations,
  type ExecutionRecord,
  type HistoryEntry,
  type Host,
  type HostRequest,
  type InstalledService,
  type ProcessDef,
} from '../api'
import { EnrollDrawer } from '../sections/EnrollDrawer'
import { canInspect, hasNodeAccess } from '../sections/inspection'
import { formatMemoryBytes } from '../util'
import {
  Button,
  type Column,
  ConfirmProvider,
  DataTable,
  DescriptionList,
  ErrorState,
  Hint,
  Loading,
  Modal,
  Mono,
  NotFound,
  Notice,
  ObjectSummary,
  OneTimeSecret,
  Panel,
  PaneSection,
  RowActions,
  SectionNav,
  SectionTitle,
  SplitPanel,
  Status,
  StatusDot,
  Tag,
  Time,
  TIME_WIDTH,
  useConfirm,
} from '@/kit'

const A = msg.assets
const D = A.hostDetail
const SECTIONS = ['overview', 'services', 'processes', 'runs', 'usage', 'history'] as const
type HostSection = (typeof SECTIONS)[number]

export function HostDetailPage() {
  const env = useRequiredEnvId()
  const { id = '', section = 'overview' } = useParams()
  const hostQ = useHost(env, id)
  const host = hostQ.data
  const known = SECTIONS.includes(section as HostSection)
  const sec = section as HostSection

  usePageCrumbs([
    host && { label: host.hostName, to: envHref(env, `assets/hosts/${enc(host.id)}/overview`) },
    known && { label: D.tabs[sec] },
  ])

  if (section === 'channels')
    return <Navigate to={envHref(env, `assets/hosts/${enc(id)}/overview`)} replace />
  if (!known) return <NotFound />
  if (hostQ.isLoading)
    return (
      <Panel padding="none">
        <PaneSection>
          <Loading />
        </PaneSection>
      </Panel>
    )
  const canKeepUsage =
    sec === 'usage' &&
    !!host &&
    isApiError(hostQ.error) &&
    (hostQ.error.status === 0 || hostQ.error.status >= 500)
  if (hostQ.error && !canKeepUsage)
    return (
      <Panel padding="none">
        <ErrorState error={hostQ.error} onRetry={() => void hostQ.refetch()} />
      </Panel>
    )
  if (!host || host.id !== id) return <NotFound />

  const base = envHref(env, `assets/hosts/${enc(host.id)}`)

  return (
    <SplitPanel
      side={
        <>
          <ObjectSummary
            name={host.hostName}
            meta={<Mono>{host.address}</Mono>}
            facts={[
              {
                label: D.overview.lifecycle,
                value: <Status domain="hostLifecycle" value={host.lifecycleStatus} />,
              },
              { label: A.hosts.cols.channel, value: <ChannelTags host={host} /> },
            ]}
          />
          <SectionNav
            label={host.hostName}
            active={sec}
            groups={[
              { items: SECTIONS.map((k) => ({ key: k, label: D.tabs[k], to: `${base}/${k}` })) },
            ]}
          />
        </>
      }
    >
      {sec === 'overview' && <OverviewTab env={env} host={host} />}
      {sec === 'services' && <ServicesTab env={env} host={host} />}
      {sec === 'processes' && <ProcessesTab env={env} host={host} />}
      {sec === 'runs' && <RunsTab env={env} host={host} />}
      {sec === 'usage' && (
        <UsageTab
          key={JSON.stringify([env, id, host.id])}
          env={env}
          host={host}
          readError={!!hostQ.error}
          retry={() => void hostQ.refetch()}
        />
      )}
      {sec === 'history' && <HistoryTab env={env} host={host} />}
    </SplitPanel>
  )
}

// 概览：IP、生命周期、执行通道标签已在左栏摘要里，这里不再重复；执行通道的明细和维护操作在下面一节。
function OverviewTab({ env, host }: { env: string; host: Host }) {
  const O = D.overview
  return (
    <PaneSection>
      {host.lifecycleStatus === 'retired' && <Notice type="warning">{A.hosts.retiredNote}</Notice>}
      <SectionTitle>{O.basic}</SectionTitle>
      {/* 列数随宽度走底座的默认（1280 起 4 列），宽屏上不只排两列、留一大片空 */}
      <DescriptionList
        items={[
          { label: O.module, value: host.businessGroup || host.topologyNode },
          { label: O.region, value: host.regionName },
          { label: O.zone, value: host.securityZoneName },
          { label: O.os, value: host.osInfo },
          { label: O.arch, value: host.arch },
          { label: O.cpu, value: host.cpu ? O.cores(host.cpu) : undefined },
          { label: O.memory, value: formatMemoryBytes(host.memoryBytes) || undefined },
          host.retiredAt ? { label: O.retiredAt, value: <Time value={host.retiredAt} /> } : false,
          host.retireReason ? { label: O.retireReason, value: host.retireReason, span: 2 } : false,
        ]}
      />
      <SectionTitle>{O.channels}</SectionTitle>
      <ChannelTable env={env} host={host} />
    </PaneSection>
  )
}

function ChannelTable({ env, host }: { env: string; host: Host }) {
  const CH = D.channels
  const navigate = useNavigate()
  const nav = useNavigation(env)
  const confirm = useConfirm()
  const canReadNode = !nav.error && hasNodeAccess(nav.data, env)
  const canAgent = canReadNode && hasNodeAccess(nav.data, env, 'node.agent:write')
  const allowInspect = canReadNode && canInspect(nav.data, env)
  const nodes = useAgentNodes(env, canReadNode)
  const bindings = useSaltBindings(env, canReadNode)
  const [enrollOpen, setEnrollOpen] = useState(false)
  const [rotated, setRotated] = useState<{ name: string; token: string } | null>(null)

  const agent = canReadNode ? nodes.data?.find((n) => n.id === host.goNodeId) : undefined
  const binding = canReadNode ? bindings.data?.find((b) => b.assetId === host.id) : undefined

  const rotate = useAction((id: string) => rotateNode(env, id), {
    invalidate: [assetKeys.nodes(env), assetKeys.hosts(env)],
    onSuccess: (res) => setRotated({ name: res.name, token: res.token }),
  })

  interface ChannelRow {
    key: string
    channel: string
    id: string
    status: React.ReactNode
    seen?: string | null
    master?: string
    kind: 'agent' | 'salt'
  }

  const rows: ChannelRow[] = [
    {
      key: 'agent',
      channel: CH.agent,
      id: agent?.name ?? CH.notEnrolled,
      status: agent ? (
        <Status domain="agent" value={agentStatus(agent)} />
      ) : (
        <StatusDot tone="neutral">{CH.notEnrolled}</StatusDot>
      ),
      seen: agent?.lastSeen,
      kind: 'agent',
    },
    {
      key: 'salt',
      channel: CH.salt,
      id: binding?.minionId ?? CH.notEnrolled,
      status: <StatusDot tone="neutral">{binding ? CH.saltStatus : CH.notEnrolled}</StatusDot>,
      master: binding ? CH.saltMaster(binding.masterIp) : undefined,
      kind: 'salt',
    },
  ]

  // 1280 宽时右栏表格只有约 720：所属主控用辅助色跟在标识后面，不单占一列（DESIGN.md 5.6 内容第 4 条）
  const cols: Column<ChannelRow>[] = [
    {
      key: 'ch',
      title: CH.cols.channel,
      width: 120,
      render: (_, r) => <span className="font-semibold">{r.channel}</span>,
    },
    {
      key: 'id',
      title: CH.cols.id,
      ellipsis: true,
      render: (_, r) => (
        <span title={r.master ? `${r.id} · ${r.master}` : r.id}>
          <Mono>{r.id}</Mono>
          {r.master && <Hint> {r.master}</Hint>}
        </span>
      ),
    },
    { key: 'st', title: CH.cols.status, width: 136, render: (_, r) => r.status },
    {
      key: 'seen',
      title: CH.cols.seen,
      width: TIME_WIDTH,
      render: (_, r) => (r.seen ? <Time value={r.seen} /> : msg.common.empty),
    },
    {
      key: 'ops',
      title: CH.cols.actions,
      width: 112,
      render: (_, r) => {
        if (r.kind === 'agent') {
          return (
            <RowActions
              actions={[
                !agent &&
                  canAgent && {
                    key: 'enroll',
                    label: CH.enroll,
                    onClick: () => setEnrollOpen(true),
                  },
                agent &&
                  canAgent && {
                    key: 'rot',
                    label: CH.rotate,
                    onClick: () =>
                      void confirm({
                        title: A.nodes.agents.rotateTitle(agent.name),
                        content: A.nodes.agents.rotateBody,
                        okText: A.nodes.agents.rotateOk,
                        warning: true,
                        onOk: () => rotate.mutateAsync(agent.id),
                      }),
                  },
              ]}
            />
          )
        }
        return (
          <RowActions
            actions={[
              allowInspect && {
                key: 'check',
                label: CH.checkSalt,
                onClick: () => navigate(envHref(env, 'assets/nodes/inspection')),
              },
            ]}
          />
        )
      },
    },
  ]

  return (
    <>
      <DataTable<ChannelRow>
        variant="inset"
        noFoot
        rowKey={(r) => r.key}
        columns={cols}
        data={rows}
        query={nodes}
        empty={{ title: CH.notEnrolled }}
      />
      <EnrollDrawer
        env={env}
        open={enrollOpen}
        prefill={{ name: host.hostName, address: host.address, nodeId: host.goNodeId }}
        onClose={() => setEnrollOpen(false)}
      />
      <Modal
        open={!!rotated}
        title={rotated ? A.nodes.agents.rotatedTitle(rotated.name) : ''}
        onClose={() => setRotated(null)}
        footer={<Button onClick={() => setRotated(null)}>{msg.common.close}</Button>}
        width={520}
      >
        {rotated && (
          <OneTimeSecret
            secret={rotated.token}
            warning={A.nodes.agents.rotatedWarning}
            filename="agent-token.txt"
          />
        )}
      </Modal>
    </>
  )
}

function ServicesTab({ env, host }: { env: string; host: Host }) {
  const SV = D.services
  const perms = usePermissions(env)
  const confirm = useConfirm()
  const canOp = perms.has('node.agent:write') || perms.has('ops.command:execute')
  const servicesQ = useHostServices(env, !!host.goNodeId)

  const list = useMemo(
    () =>
      (servicesQ.data ?? []).filter(
        (x) => x.nodeId === host.goNodeId || x.nodeName === host.hostName,
      ),
    [servicesQ.data, host],
  )

  const runAction = useAction(
    ({ svc, action }: { svc: InstalledService; action: 'start' | 'stop' | 'restart' | 'status' }) =>
      submitServiceOperation(env, svc, action),
    {
      invalidate: [assetKeys.hostServices(env)],
      success: SV.submitted,
    },
  )

  // 应用和版本总是一起看，合成一列；1280 宽时右栏表格只有约 720（DESIGN.md 5.6 内容第 4 条）
  const cols: Column<InstalledService>[] = [
    {
      key: 'app',
      title: SV.cols.app,
      ellipsis: true,
      render: (_, r) => (
        <span title={`${r.application} ${r.version}`}>
          <span className="font-semibold">{r.application}</span>{' '}
          <Hint>
            <Mono>{r.version}</Mono>
          </Hint>
        </span>
      ),
    },
    {
      key: 'target',
      title: SV.cols.target,
      width: 104,
      render: (_, r) => r.environment || msg.common.empty,
    },
    {
      key: 'fmt',
      title: SV.cols.format,
      width: 88,
      render: (_, r) => <Tag>{r.packageFormat}</Tag>,
    },
    {
      key: 'last',
      title: SV.cols.last,
      width: 160,
      ellipsis: true,
      render: (_, r) => <ServiceLastOp env={env} node={r.nodeId} app={r.application} />,
    },
    {
      key: 'ops',
      title: SV.cols.actions,
      width: 192,
      render: (_, r) =>
        canOp ? (
          <RowActions
            actions={[
              {
                key: 'status',
                label: SV.status,
                onClick: () => runAction.mutate({ svc: r, action: 'status' }),
              },
              {
                key: 'restart',
                label: SV.restart,
                onClick: () =>
                  void confirm({
                    title: SV.actionTitle(SV.restart, r.application),
                    content: SV.actionBody(host.hostName),
                    okText: SV.restart,
                    warning: true,
                    onOk: () => runAction.mutateAsync({ svc: r, action: 'restart' }),
                  }),
              },
              {
                key: 'start',
                label: SV.start,
                onClick: () => runAction.mutate({ svc: r, action: 'start' }),
              },
              {
                key: 'stop',
                label: SV.stop,
                danger: true,
                onClick: () =>
                  void confirm({
                    title: SV.actionTitle(SV.stop, r.application),
                    content: SV.actionBody(host.hostName),
                    okText: SV.stop,
                    danger: true,
                    onOk: () => runAction.mutateAsync({ svc: r, action: 'stop' }),
                  }),
              },
            ]}
          />
        ) : null,
    },
  ]

  // 只有一张表的分区：表格直接铺满右栏，没有数据时空态在右栏居中，不只占上半截
  return (
    <DataTable<InstalledService>
      variant="bare"
      noFoot
      rowKey={(r) => `${r.nodeId}:${r.application}:${r.releaseId}`}
      columns={cols}
      data={list}
      query={servicesQ}
      empty={{ title: host.goNodeId ? SV.empty : SV.emptyNoAgent }}
    />
  )
}

function ServiceLastOp({ env, node, app }: { env: string; node: string; app: string }) {
  const ops = useServiceOperations(env, node, app, true)
  const latest = ops.data?.[0]
  if (!latest) return <span className="text-13 text-muted-foreground">{msg.common.empty}</span>
  const label = labelOf(D.services.actions, latest.action, 'assets.serviceAction')
  return <span>{D.services.opState(label, statusOf('nodeJob', latest.status).label)}</span>
}

function ProcessesTab({ env, host }: { env: string; host: Host }) {
  const P = D.processes
  const procs = useProcesses(env)
  const list = useMemo(
    () =>
      (procs.data ?? []).filter(
        (p) => (p.hostNames ?? []).includes(host.hostName) || (p.hostNames ?? []).includes(host.id),
      ),
    [procs.data, host],
  )
  const cols: Column<ProcessDef>[] = [
    {
      key: 'name',
      title: P.cols.name,
      render: (_, r) => <span className="font-semibold">{r.name}</span>,
    },
    {
      key: 'proc',
      title: P.cols.process,
      width: 160,
      render: (_, r) => <Mono>{r.processName || msg.common.empty}</Mono>,
    },
    {
      key: 'port',
      title: P.cols.port,
      width: 96,
      align: 'right',
      render: (_, r) => r.port || msg.common.empty,
    },
    {
      key: 'dir',
      title: P.cols.dir,
      render: (_, r) => <Mono>{r.workDir || msg.common.empty}</Mono>,
    },
  ]
  return (
    <DataTable<ProcessDef>
      variant="bare"
      noFoot
      rowKey={(r) => r.id}
      columns={cols}
      data={list}
      query={procs}
      empty={{ title: P.empty }}
    />
  )
}

function RunsTab({ env, host }: { env: string; host: Host }) {
  const R = D.runs
  const perms = usePermissions(env)
  const runs = useExecutionsFor(env, host.hostName, perms.has('ops.record:read'))
  const cols: Column<ExecutionRecord>[] = [
    {
      key: 'type',
      title: R.cols.type,
      width: 112,
      render: (_, r) => (
        <Tag>{r.typeLabel || labelOf(msg.ops.execType, r.type, 'ops.execType')}</Tag>
      ),
    },
    {
      key: 'name',
      title: R.cols.name,
      render: (_, r) => <span className="font-semibold">{r.name}</span>,
    },
    {
      key: 'status',
      title: R.cols.status,
      width: 112,
      render: (_, r) => <Status domain="execution" value={r.status} />,
    },
    {
      key: 'actor',
      title: R.cols.actor,
      width: 120,
      render: (_, r) => formatActorName(r.actor) || msg.common.empty,
    },
    {
      key: 'time',
      title: R.cols.time,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.startedAt} />,
    },
  ]
  // 匹配规则只写在表脚一处，不放常驻提示条，空态也不再重复
  return (
    <DataTable<ExecutionRecord>
      variant="bare"
      rowKey={(r) => r.id}
      columns={cols}
      data={runs.data ?? []}
      query={runs}
      footExtra={<Hint>{R.note}</Hint>}
      empty={{ title: R.empty }}
    />
  )
}

interface UsageProps {
  env: string
  host: Host
  readError: boolean
  retry: () => void
}

function UsageTab(props: UsageProps) {
  const canWrite = useHostWriteAccess(props.env)
  return <UsageContent key={String(canWrite)} {...props} canWrite={canWrite} />
}

function UsageContent({
  env,
  host,
  canWrite,
  readError,
  retry,
}: UsageProps & { canWrite: boolean }) {
  const U = D.usage
  const reqs = useHostRequests(env, host.id)
  const [action, setAction] = useState<HostAction>()
  const records = reqs.data?.filter(
    (r) => r.assetId === host.id || (!!host.nativeAssetId && r.assetId === host.nativeAssetId),
  )
  const active = records?.find((r) => r.state === 'assigned' || r.state === 'requested')
  const ready = !!records && !readError && !reqs.error && records.length === reqs.data?.length
  const stale =
    !ready ||
    (action && 'record' in action
      ? action.record.id !== active?.id ||
        action.record.revision !== active?.revision ||
        action.record.state !== active?.state
      : !!active || host.lifecycleStatus === 'retired')

  const cols: Column<HostRequest>[] = [
    {
      key: 'user',
      title: U.cols.user,
      width: 140,
      render: (_, r) => r.requesterName || r.requester,
    },
    { key: 'purpose', title: U.cols.purpose, render: (_, r) => r.purpose || msg.common.empty },
    {
      key: 'state',
      title: U.cols.state,
      width: 112,
      render: (_, r) => <Status domain="resourceRequest" value={r.state} />,
    },
    {
      key: 'updated',
      title: U.cols.updated,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.updatedAt} />,
    },
  ]

  return (
    <>
      <PaneSection>
        <SectionTitle
          extra={
            <>
              {canWrite && ready && host.lifecycleStatus !== 'retired' && !active && (
                <Button onClick={() => setAction({ kind: 'use' })}>{U.register}</Button>
              )}
              {canWrite && ready && active && (
                <Button
                  variant="destructive-outline"
                  onClick={() =>
                    setAction({
                      kind: active.state === 'requested' ? 'withdraw' : 'return',
                      record: active,
                    })
                  }
                >
                  {active.state === 'requested' ? U.withdraw : U.giveBack}
                </Button>
              )}
            </>
          }
        >
          {U.current}
        </SectionTitle>
        {readError && !action && (
          <Notice
            type="error"
            action={
              <Button variant="outline" size="sm" onClick={retry}>
                {M.load}
              </Button>
            }
          >
            {M.readError}
          </Notice>
        )}
        {records && records.length !== reqs.data?.length && (
          <Notice type="error">{M.changed}</Notice>
        )}
        {active ? (
          <DescriptionList
            items={[
              { label: U.user, value: active.requesterName || active.requester },
              { label: U.purpose, value: active.purpose },
              { label: U.since, value: <Time value={active.createdAt} /> },
            ]}
          />
        ) : (
          ready && <span className="text-muted-foreground">{U.none}</span>
        )}
        <SectionTitle>{U.records}</SectionTitle>
        {canWrite && action && (
          <ConfirmProvider>
            <HostActionModal
              env={env}
              host={host}
              action={action}
              stale={stale}
              onClose={() => setAction(undefined)}
            />
          </ConfirmProvider>
        )}
      </PaneSection>
      {/* 使用记录铺满右栏剩下的高度，没有记录时空态在这块居中 */}
      <DataTable<HostRequest>
        variant="bare"
        noFoot
        rowKey={(r) => r.id}
        columns={cols}
        data={records}
        query={reqs}
        empty={{ title: U.empty }}
      />
    </>
  )
}

function HistoryTab({ env, host }: { env: string; host: Host }) {
  const H = D.history
  const hist = useObjectHistory(env, host.id)
  // 动作按审计字典翻译（与审计日志同一份），悬停看原始动作码
  const cols: Column<HistoryEntry>[] = [
    { key: 'time', title: H.cols.time, width: TIME_WIDTH, render: (_, r) => <Time value={r.at} /> },
    { key: 'actor', title: H.cols.actor, width: 120, ellipsis: true, render: (_, r) => r.actor },
    {
      key: 'action',
      title: H.cols.action,
      width: 148,
      ellipsis: true,
      render: (_, r) => <span title={r.action}>{formatAuditAction(r.action)}</span>,
    },
    {
      key: 'reason',
      title: H.cols.reason,
      ellipsis: true,
      render: (_, r) => r.reason || msg.common.empty,
    },
    { key: 'rev', title: H.cols.revision, width: 72, render: (_, r) => `V${r.revision}` },
  ]
  return (
    <DataTable<HistoryEntry>
      variant="bare"
      noFoot
      rowKey={(r) => String(r.seq)}
      columns={cols}
      data={hist.data ?? []}
      query={hist}
      empty={{ title: H.empty }}
    />
  )
}
