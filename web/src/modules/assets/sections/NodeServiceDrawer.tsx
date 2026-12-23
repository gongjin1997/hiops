// 执行节点 › 本地服务（docs/design/页面设计.md 7.15）：节点本机按本地服务策略为本环境登记的服务单元，
// 在这里查询状态、启动、重载、停止。动作由节点领取后在本机执行并回执；页面列出最近 20 次动作，有没结束的就每秒刷新。

import { msg } from '@/i18n'
import { labelOf } from '@/lib/status'
import { useAction } from '@/lib/query/action'
import {
  assetKeys,
  nodeWorkPending,
  submitNodeLifecycle,
  useNodeLifecycle,
  type AgentNode,
  type NodeLifecycleOperationView,
  type NodeServiceAction,
} from '../api'
import { formatTime } from '@/lib/format'
import {
  Button,
  type Column,
  DataTable,
  DescriptionList,
  FormDrawer,
  Notice,
  rowExpansion,
  Status,
  Time,
  TIME_WIDTH,
  useConfirm,
} from '@/kit'

const SV = msg.assets.nodes.service
const ACTIONS: NodeServiceAction[] = ['status', 'start', 'reload', 'stop']

export function NodeServiceDrawer({
  env,
  node,
  canControl,
  onClose,
}: {
  env: string
  node: AgentNode
  canControl: boolean
  onClose: () => void
}) {
  const confirm = useConfirm()
  const list = useNodeLifecycle(env, node.id)
  const items = list.data?.items ?? []
  const busy = items.some((o) => nodeWorkPending(o.status))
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

  const empty = <span className="text-muted-foreground">{msg.common.empty}</span>
  const actionLabel = (r: NodeLifecycleOperationView) =>
    labelOf(SV.actions, r.action, 'assets.nodeServiceAction')
  // 抽屉 720 宽，表格全部列都要放得下（DESIGN.md 5.6）：发起人和结束时间收进展开行
  const cols: Column<NodeLifecycleOperationView>[] = [
    { key: 'action', title: SV.cols.action, width: 96, render: (_, r) => actionLabel(r) },
    {
      key: 'status',
      title: SV.cols.status,
      width: 128,
      render: (_, r) => <Status domain="nodeJob" value={r.status} />,
    },
    {
      key: 'state',
      title: SV.cols.state,
      width: 104,
      render: (_, r) => (r.state ? <Status domain="serviceUnit" value={r.state} /> : empty),
    },
    {
      key: 'created',
      title: SV.cols.created,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.createdAt} />,
    },
  ]
  const details = rowExpansion<NodeLifecycleOperationView>({
    show: SV.show,
    hide: SV.hide,
    name: (r) => actionLabel(r) + ' ' + formatTime(r.createdAt),
    render: (r) => (
      <DescriptionList
        items={[
          { label: SV.cols.actor, value: r.actor },
          { label: SV.cols.finished, value: r.finishedAt && <Time value={r.finishedAt} /> },
        ]}
      />
    ),
  })

  const locked = busy || run.isPending || !!node.disabledAt
  return (
    <FormDrawer
      open
      readOnly
      size={720}
      title={SV.title(node.name)}
      onClose={onClose}
      onSubmit={onClose}
      extraFooter={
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
      <Notice>{SV.intro}</Notice>
      {canControl && node.disabledAt && <Notice type="warning">{SV.disabled}</Notice>}
      {canControl && !node.disabledAt && busy && <Notice type="info">{SV.pending}</Notice>}
      <DataTable<NodeLifecycleOperationView>
        variant="inset"
        noFoot
        rowKey={(r) => r.id}
        columns={cols}
        expansion={details}
        data={items}
        query={list}
        empty={{ title: SV.empty, description: SV.emptyDesc }}
      />
    </FormDrawer>
  )
}
