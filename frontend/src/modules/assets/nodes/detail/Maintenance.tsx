// Agent 维护：节点上报过的发行版本里挑一个安装或升级，或者卸载；下面是最近 20 次维护。
// 版本由主机监督器下载、校验后上报，页面不让人手填版本号。
import { msg } from '@/i18n'
import {
  Button,
  type Column,
  DataTable,
  Digits,
  ErrorState,
  LOADED,
  Loading,
  Mono,
  Notice,
  PaneSection,
  RowActions,
  SectionTitle,
  Status,
  Tag,
  Time,
  TIME_WIDTH,
  useConfirm,
  Hint,
} from '@/kit'
import { usePermissions } from '@/lib/auth'
import { useAction } from '@/lib/query/action'
import { isApiError } from '@/lib/request/errors'
import { labelOf } from '@/lib/status'
import {
  type AgentNode,
  agentStatus,
  assetKeys,
  maintainNode,
  type NodeAgentCandidateView,
  type NodeAgentMaintenanceView,
  type NodeMaintenanceAction,
  nodeWorkPending,
  useNodeMaintenance,
} from '../../api'

const M = msg.assets.nodes.maintain
type Change = Exclude<NodeMaintenanceAction, 'uninstall'>

/** 主机上现在有没有 Agent：看最近一次成功的维护；没有记录时两个动作都给。 */
function changes(node: AgentNode, items: NodeAgentMaintenanceView[]): Change[] {
  const last = items.find((i) => i.status === 'succeeded' || i.status === 'rolled_back')
  if (last) return [last.action === 'uninstall' ? 'install' : 'upgrade']
  return agentStatus(node) === 'online' ? ['upgrade', 'install'] : ['install', 'upgrade']
}

export function Maintenance({ env, node }: { env: string; node: AgentNode }) {
  const confirm = useConfirm()
  const list = useNodeMaintenance(env, node.id)
  const canWrite = usePermissions(env).has('node.agent:write') && !node.disabledAt && !list.error
  const run = useAction(
    ({ action, version }: { action: NodeMaintenanceAction; version?: string }) =>
      maintainNode(env, node.id, version ? { action, version } : { action }),
    {
      success: M.submitted,
      errorToast: false,
      invalidate: [assetKeys.nodeMaintenance(env, node.id), assetKeys.nodes(env)],
    },
  )
  if (list.isLoading) return <Loading />
  if (!list.data || (isApiError(list.error) && list.error.status === 403))
    return <ErrorState error={list.error} onRetry={() => void list.refetch()} />
  const { items, candidates: versions } = list.data
  const busy = items.some((i) => nodeWorkPending(i.status))
  const change = (action: Change, version: string) =>
    void confirm({
      title:
        action === 'install'
          ? M.installTitle(node.name, version)
          : M.upgradeTitle(node.name, version),
      content: action === 'install' ? M.installBody : M.upgradeBody,
      okText: M.actions[action],
      warning: true,
      onOk: () => run.mutateAsync({ action, version }),
    })
  const uninstall = () =>
    void confirm({
      title: M.uninstallTitle(node.name),
      content: M.uninstallBody,
      okText: M.actions.uninstall,
      danger: true,
      onOk: () => run.mutateAsync({ action: 'uninstall' }),
    })

  const offered = changes(node, items)
  const candidates: Column<NodeAgentCandidateView>[] = [
    {
      key: 'version',
      title: M.cols.version,
      ellipsis: true,
      render: (_, r) => (
        <span className="inline-flex items-center gap-2 align-middle">
          <Digits>{r.version}</Digits>
          {r.version === node.agentVersion && <Tag>{M.current}</Tag>}
        </span>
      ),
    },
    {
      key: 'sha',
      title: M.cols.sha256,
      width: 152,
      render: (_, r) => (
        <span title={r.sha256}>
          <Mono>{r.sha256.slice(0, 12)}</Mono>
        </span>
      ),
    },
    {
      key: 'received',
      title: M.cols.received,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.receivedAt} />,
    },
  ]
  if (canWrite)
    candidates.push({
      key: 'ops',
      title: M.cols.actions,
      width: 128,
      render: (_, r) => (
        <RowActions
          actions={offered.map((action) => ({
            key: action,
            label: M.actions[action],
            onClick: () => change(action, r.version),
            disabled: busy || (action === 'upgrade' && r.version === node.agentVersion),
            disabledReason: busy ? M.pending : M.running,
          }))}
        />
      ),
    })
  const history: Column<NodeAgentMaintenanceView>[] = [
    {
      key: 'action',
      title: M.cols.action,
      width: 80,
      render: (_, r) => labelOf(M.actions, r.action, 'assets.nodeMaintenance'),
    },
    {
      key: 'version',
      title: M.cols.version,
      ellipsis: true,
      render: (_, r) => (r.version ? <Digits>{r.version}</Digits> : msg.common.empty),
    },
    {
      key: 'status',
      title: M.cols.status,
      width: 152,
      render: (_, r) => <Status domain="nodeMaintenance" value={r.status} />,
    },
    { key: 'actor', title: M.cols.actor, width: 112, ellipsis: true, render: (_, r) => r.actor },
    {
      key: 'created',
      title: M.cols.created,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.createdAt} />,
    },
    {
      key: 'finished',
      title: M.cols.finished,
      width: TIME_WIDTH,
      showFrom: 900,
      render: (_, r) => <Time value={r.finishedAt} />,
    },
  ]

  return (
    <PaneSection>
      {busy && <Notice type="info">{M.pending}</Notice>}
      <SectionTitle
        extra={
          canWrite &&
          offered.includes('upgrade') && (
            <Button variant="destructive-outline" disabled={busy} onClick={uninstall}>
              {M.uninstall}
            </Button>
          )
        }
      >
        {M.candidates}
      </SectionTitle>
      <Hint>{M.candidatesHint}</Hint>
      <DataTable<NodeAgentCandidateView>
        variant="inset"
        noFoot
        rowKey={(r) => r.version}
        columns={candidates}
        data={versions}
        query={list}
        empty={{ title: M.noCandidates, description: M.noCandidatesDesc }}
      />
      <SectionTitle>{M.history}</SectionTitle>
      <DataTable<NodeAgentMaintenanceView>
        variant="inset"
        noFoot
        rowKey={(r) => r.id}
        columns={history}
        data={items}
        query={LOADED}
        empty={{ title: M.noHistory }}
      />
    </PaneSection>
  )
}
