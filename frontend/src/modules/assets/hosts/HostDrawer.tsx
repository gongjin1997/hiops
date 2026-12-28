// 添加、编辑主机。编辑只提交改过的字段；接入了 hiops-agent 的主机，名称和 IP 不能改。
import { msg } from '@/i18n'
import { Form, FormEditor, FormSection, Input, Select, Textarea } from '@/kit'
import { statusOptions } from '@/lib/status'
import {
  assetKeys,
  createHost,
  type Host,
  type HostInput,
  type HostPatch,
  updateHost,
} from '../api'
import { PlaceFields, type PlaceValues } from '../PlaceFields'
import { isValidIpAddress } from '../util'
import { labelLines, readLabels } from './labels'

const H = msg.assets.hosts
const F = H.form

interface Values extends PlaceValues {
  hostName: string
  address: string
  lifecycleStatus: HostInput['lifecycleStatus']
  labels: string
  description: string
}

const valuesOf = (host: Host | undefined): Partial<Values> => ({
  hostName: host?.hostName ?? '',
  address: host?.address ?? '',
  topologyNodeId: host?.topologyNodeId || undefined,
  regionId: host?.regionId || undefined,
  securityZoneId: host?.securityZoneId || undefined,
  labels: labelLines(host?.labels),
  description: host?.description ?? '',
  ...(!host && { lifecycleStatus: 'active' }),
})

/** 和打开时相比改了哪些；没改的字段不提交，免得把别人刚改的盖掉。 */
function patchOf(before: Partial<Values>, now: Values): HostPatch {
  const patch: HostPatch = {}
  for (const key of [
    'hostName',
    'address',
    'topologyNodeId',
    'regionId',
    'securityZoneId',
    'description',
  ] as const) {
    const next = now[key]?.trim() ?? ''
    if (next !== (before[key] ?? '')) patch[key] = next
  }
  if (now.labels.trim() !== before.labels) patch.labels = readLabels(now.labels).labels
  return patch
}

export function HostDrawer({
  env,
  host,
  onClose,
}: {
  env: string
  /** 不传是添加 */
  host?: Host
  onClose: () => void
}) {
  const [form] = Form.useForm<Values>()
  const initial = valuesOf(host)
  const locked = !!host?.nodeId
  return (
    <FormEditor
      title={host ? H.editTitle(host.hostName) : H.add}
      submitText={host ? msg.common.save : H.add}
      form={form}
      initial={initial}
      save={async (v) => {
        const patch = patchOf(initial, v)
        if (host) return Object.keys(patch).length ? updateHost(env, host, patch) : host
        return createHost(env, {
          ...patch,
          hostName: v.hostName.trim(),
          address: v.address.trim(),
          lifecycleStatus: v.lifecycleStatus,
        })
      }}
      saved={(saved) => (host ? H.editDone : H.addDone)(saved.hostName)}
      invalidate={[assetKeys.all(env)]}
      onClose={onClose}
    >
      <Form.Item
        name="hostName"
        label={H.cols.name}
        extra={locked ? F.locked : F.nameHint}
        rules={[
          { required: true, whitespace: true, message: F.nameRequired },
          { pattern: /^[\w.-]*$/, message: F.nameHint },
        ]}
      >
        <Input maxLength={32} autoFocus={!locked} spellCheck={false} disabled={locked} />
      </Form.Item>
      <Form.Item
        name="address"
        label={H.cols.ip}
        required
        rules={[
          {
            validator: (_, v: string) =>
              isValidIpAddress(v) ? Promise.resolve() : Promise.reject(new Error(F.invalidIp)),
          },
        ]}
      >
        <Input maxLength={64} spellCheck={false} disabled={locked} />
      </Form.Item>
      {!host && (
        <Form.Item name="lifecycleStatus" label={H.cols.lifecycle}>
          <Select options={statusOptions('hostLifecycle', ['active', 'maintenance', 'planned'])} />
        </Form.Item>
      )}
      <FormSection>{F.belonging}</FormSection>
      <PlaceFields env={env} placeholder={{ node: F.auto, place: F.auto }} help={F.placeHelp} />
      <FormSection>{F.more}</FormSection>
      <Form.Item
        name="labels"
        label={F.labels}
        extra={F.labelsHelp}
        rules={[
          {
            validator: (_, text?: string) => {
              const { problem } = readLabels(text)
              return problem ? Promise.reject(new Error(problem)) : Promise.resolve()
            },
          },
        ]}
      >
        <Textarea rows={3} spellCheck={false} placeholder={F.labelsPlaceholder} />
      </Form.Item>
      <Form.Item name="description" label={F.description}>
        <Textarea rows={3} maxLength={500} />
      </Form.Item>
    </FormEditor>
  )
}
