// 软件与服务：平台在这台主机上装过的服务，可以查状态、启停。
import { msg } from '@/i18n'
import {
  type Column,
  DataTable,
  Hint,
  KindIcon,
  Mono,
  RowActions,
  type RowActionDef,
  Status,
  Tag,
  useConfirm,
} from '@/kit'
import { usePermissions } from '@/lib/auth'
import { useAction } from '@/lib/query/action'
import { labelOf } from '@/lib/status'
import {
  assetKeys,
  type Host,
  type InstalledService,
  type ServiceAction,
  submitServiceOperation,
  useHostServices,
} from '../../api'

const SV = msg.assets.hostDetail.services

export function Services({ env, host }: { env: string; host: Host }) {
  const perms = usePermissions(env)
  const confirm = useConfirm()
  const canOperate = perms.has('node.agent:write') || perms.has('ops.command:execute')
  const services = useHostServices(env, !!host.goNodeId)
  const rows = (services.data ?? []).filter((s) => s.nodeId === host.goNodeId)

  const run = useAction(
    ({ service, action }: { service: InstalledService; action: ServiceAction }) =>
      submitServiceOperation(env, service, action),
    { invalidate: [assetKeys.hostServices(env)], success: SV.submitted },
  )
  // 停止、重启会中断业务，先确认；查询和启动直接提交
  const act = (service: InstalledService, action: ServiceAction): RowActionDef => ({
    key: action,
    label: SV[action],
    danger: action === 'stop',
    onClick: () => {
      if (action === 'status' || action === 'start') return run.mutate({ service, action })
      void confirm({
        title: SV.actionTitle(SV[action], service.application),
        content: SV.actionBody(host.hostName),
        okText: SV[action],
        ...(action === 'stop' ? { danger: true } : { warning: true }),
        onOk: () => run.mutateAsync({ service, action }),
      })
    },
  })

  const columns: Column<InstalledService>[] = [
    {
      // 应用和版本总是一起看，合成一列
      key: 'app',
      title: SV.cols.app,
      ellipsis: true,
      render: (_, r) => (
        <span
          className="inline-flex max-w-full items-center gap-2 align-middle"
          title={`${r.application} ${r.version}`}
        >
          <KindIcon kind="service" />
          <span className="truncate font-semibold">{r.application}</span>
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
      key: 'format',
      title: SV.cols.format,
      width: 148,
      showFrom: 860,
      render: (_, r) => <Tag>{r.packageFormat}</Tag>,
    },
    {
      key: 'last',
      title: SV.cols.last,
      width: 184,
      render: (_, r) =>
        r.lastOperation ? (
          <span className="inline-flex items-center gap-2 whitespace-nowrap align-middle">
            {labelOf(SV.actions, r.lastOperation.action, 'assets.serviceAction')}
            <Status domain="nodeJob" value={r.lastOperation.status} />
          </span>
        ) : (
          msg.common.empty
        ),
    },
  ]
  if (canOperate)
    columns.push({
      key: 'ops',
      title: SV.cols.actions,
      width: 176,
      render: (_, r) => (
        <RowActions
          actions={[act(r, 'status'), act(r, 'restart'), act(r, 'start'), act(r, 'stop')]}
        />
      ),
    })

  return (
    <DataTable<InstalledService>
      variant="bare"
      noFoot
      rowKey={(r) => `${r.nodeId}:${r.application}:${r.releaseId}`}
      columns={columns}
      data={rows}
      query={services}
      empty={{ title: host.goNodeId ? SV.empty : SV.emptyNoAgent }}
    />
  )
}
