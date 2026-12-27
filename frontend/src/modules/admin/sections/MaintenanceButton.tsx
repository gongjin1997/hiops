import { Button, useConfirm } from '@/kit'
import { msg } from '@/i18n'
import { envKeys } from '@/lib/env'
import { useAction } from '@/lib/query/action'
import { adminApi, adminKeys, type SystemEnvironment } from '../api'

const M = msg.admin.env.maintenance

/** 开始或结束维护。维护期间环境只能查看，由服务端逐个接口拒绝写操作。 */
export function MaintenanceButton({ env }: { env: SystemEnvironment }) {
  const confirm = useConfirm()
  const next = !env.maintenanceReadOnly
  const save = useAction(
    () => adminApi.setMaintenance(env.id, { maintenanceReadOnly: next, revision: env.revision }),
    {
      invalidate: [adminKeys.env(env.id), adminKeys.envs, envKeys.list],
      success: next ? M.started : M.ended,
    },
  )
  const ask = () =>
    void confirm({
      title: next ? M.startTitle(env.name) : M.endTitle(env.name),
      content: next ? M.startBody : M.endBody,
      okText: next ? M.start : M.end,
      warning: next,
      onOk: () => save.mutateAsync(),
    })
  return (
    <Button variant="outline" onClick={ask} loading={save.isPending}>
      {next ? M.start : M.end}
    </Button>
  )
}
