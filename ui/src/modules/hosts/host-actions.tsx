import { z } from 'zod'
import { confirm } from '@/components/common/confirm'
import { FormDialog } from '@/components/common/form-dialog'
import { Field } from '@/components/ui/form'
import { Input } from '@/components/ui/input'
import { Select } from '@/components/ui/select'
import { useRefresh } from '@/hooks/use-refresh'
import { actOrStay } from '@/lib/act'
import { useAuthStore } from '@/stores/auth'
import type { Host } from '@/types/api'
import { hostApi, installNames } from './api'

const schema = z.object({
  name: z.string().trim().min(1, '请填主机名'),
  ip: z.string().trim().min(1, '请填 IP'),
  env: z.string(),
})

export function EditHost({ host: h, onClose }: { host: Host; onClose: () => void }) {
  const envs = useAuthStore((s) => s.me?.envs) ?? []
  const refresh = useRefresh()
  const used = h.installs.length > 0
  return (
    <FormDialog
      title={`修改 ${h.name}`}
      schema={schema}
      initial={{ name: h.name, ip: h.ip, env: h.env }}
      onClose={onClose}
      onSubmit={async (v) => {
        await hostApi.update(h.id, v)
        await refresh('hosts', 'host')
      }}
    >
      <Field name="name" label="主机名">
        {(f) => <Input {...f} autoFocus />}
      </Field>
      <Field
        name="ip"
        label="IP"
        description={`装软件时用这个地址。这台机器有：${(h.facts.ips ?? []).join('、')}${
          used ? '。改了以后，要到装在上面的软件里点“改设置 → 保存并执行”才用上' : ''
        }`}
      >
        {(f) => <Input {...f} />}
      </Field>
      {envs.length > 1 && (
        <Field
          name="env"
          label="环境"
          description={used ? `装着 ${installNames(h)}，卸载以后才能换` : undefined}
        >
          {(f) => (
            <Select
              {...f}
              disabled={used}
              options={envs.map((e) => ({ value: e.id, label: e.name }))}
            />
          )}
        </Field>
      )}
    </FormDialog>
  )
}

/** 删除一台机器。上面还装着东西时说清楚该怎么办，不让删 */
export function useRemoveHost() {
  const refresh = useRefresh()
  return (h: Host): Promise<boolean> => {
    if (h.installs.length)
      return confirm({
        title: `${h.name} 还不能删`,
        description: `上面还装着 ${installNames(h)}。先把它们卸载，或者在“改设置”里去掉、换掉这台机器。机器已经没了也一样，卸载时可以选“只删记录”。`,
        confirmText: '知道了',
      }).then(() => false)
    return confirm({
      title: `从平台上删除 ${h.name}？`,
      description: `平台不再管这台机器，操作记录会留着。机器上的节点程序会自己卸掉${
        h.online ? '' : '；它现在离线，等连得上平台时再卸'
      }。`,
      danger: true,
      onConfirm: actOrStay(async () => {
        await hostApi.remove(h.id)
        await refresh('hosts')
      }, `已删除 ${h.name}`),
    })
  }
}
