// 本地服务（页面设计「执行节点」）：节点本机按本地服务策略为本环境登记的服务单元，
// 在这里查询状态、启动、重载、停止。动作由节点领取后在本机执行并回执；有没结束的动作时每秒刷新。
import { msg } from '@/i18n'
import {
  Button,
  type Column,
  DataTable,
  Notice,
  PaneSection,
  SectionTitle,
  Status,
  Time,
  TIME_WIDTH,
  useConfirm,
} from '@/kit'
import { usePermissions } from '@/lib/auth'
import { useAction } from '@/lib/query/action'
import { labelOf } from '@/lib/status'
import {
  type AgentNode,
  assetKeys,
  type NodeLifecycleOperationView,
  type NodeServiceAction,
  nodeWorkPending,
  submitNodeLifecycle,
  useNodeLifecycle,
} from '../../api'

const SV = msg.assets.nodes.service
const ACTIONS: NodeServiceAction[] = ['status', 'start', 'reload', 'stop']

export function LocalService({ env, node }: { env: string; node: AgentNode }) {
  const confirm = useConfirm()
  const perms = usePermissions(env)
  const list = useNodeLifecycle(env, node.id)
  const items = list.data?.items
  const canControl =
    !!items && !list.error && perms.has('node.agent:write') && perms.has('node.service:control')
  const busy = items?.some((o) => nodeWorkPending(o.status))
  const run = useAction((action: NodeServiceAction) => submitNodeLifecycle(env, node.id, action), {
    success: SV.submitted,
    invalidate: [assetKeys.nodeLifecycle(env, node.id)],
  })
  const submit = (action: NodeServiceAction) =>
    action === 'stop'
      ? void confirm({
          title: SV.stopTitle(node.name),
          content: SV.stopBody,
          okText: SV.actions.stop,
          danger: true,
          onOk: () => run.mutateAsync(action),
        })
      : run.mutate(action)

  const columns: Column<NodeLifecycleOperationView>[] = [
    {
      key: 'action',
      title: SV.cols.action,
      render: (_, r) => labelOf(SV.actions, r.action, 'assets.nodeServiceAction'),
    },
    {
      key: 'status',
      title: SV.cols.status,
      width: 124,
      render: (_, r) => <Status domain="nodeJob" value={r.status} />,
    },
    {
      key: 'state',
      title: SV.cols.state,
      width: 104,
      render: (_, r) =>
        r.state ? <Status domain="serviceUnit" value={r.state} /> : msg.common.empty,
    },
    { key: 'actor', title: SV.cols.actor, width: 112, ellipsis: true, render: (_, r) => r.actor },
    {
      key: 'created',
      title: SV.cols.created,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.createdAt} />,
    },
    {
      key: 'finished',
      title: SV.cols.finished,
      width: TIME_WIDTH,
      showFrom: 880,
      render: (_, r) => <Time value={r.finishedAt} />,
    },
  ]
  const locked = busy || run.isPending || !!node.disabledAt
  return (
    <PaneSection>
      <Notice>{SV.intro}</Notice>
      {canControl && node.disabledAt && <Notice type="warning">{SV.disabled}</Notice>}
      {canControl && !node.disabledAt && busy && <Notice type="info">{SV.pending}</Notice>}
      <SectionTitle
        extra={
          canControl &&
          ACTIONS.map((a) => (
            <Button
              variant={a === 'stop' ? 'destructive-outline' : 'outline'}
              key={a}
              disabled={locked}
              onClick={() => submit(a)}
            >
              {SV.actions[a]}
            </Button>
          ))
        }
      >
        {SV.history}
      </SectionTitle>
      <DataTable<NodeLifecycleOperationView>
        variant="inset"
        noFoot
        rowKey={(r) => r.id}
        columns={columns}
        data={items}
        query={list}
        empty={{ title: SV.empty, description: SV.emptyDesc }}
      />
    </PaneSection>
  )
}
