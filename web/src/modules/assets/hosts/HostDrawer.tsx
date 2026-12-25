// 添加、编辑主机。编辑只提交改过的字段；接入了执行通道或还在规划里的主机，名称和 IP 不能改。
import { msg } from '@/i18n'
import { Form, FormDrawer, FormSection, Input, Notice, Select, Textarea } from '@/kit'
import {
  createHost,
  updateHost,
  type Host,
  type HostInput,
  type HostPatch,
  type MasterDataItem,
  type TopologyNode,
} from '../api'
import { useHostWrite } from '../hostForms'
import M from '../hostMessages.json'
import { masterPlaces, masterValue, topologyPlaces } from '../places'
import { isValidIpAddress } from '../util'
import { labelLines, readLabels } from './labels'

const H = msg.assets.hosts
const F = H.form

interface Values {
  hostName: string
  address: string
  lifecycleStatus?: HostInput['lifecycleStatus']
  regionId?: string
  securityZoneId?: string
  topologyNodeId?: string
  labels?: string
  description?: string
}

export const hasChannel = (h: Host) => !!(h.goNodeId || h.saltMinionId)

function initialValues(host: Host | undefined, master: MasterDataItem[] | undefined): Values {
  if (!host) return { hostName: '', address: '', lifecycleStatus: 'active' }
  return {
    hostName: host.hostName,
    address: host.address,
    regionId: masterValue(master, host.regionId),
    securityZoneId: masterValue(master, host.securityZoneId),
    topologyNodeId: host.topologyNodeId || undefined,
    labels: labelLines(host.labels),
    description: host.description ?? '',
  }
}

/** 和打开时相比改了哪些；没改的字段不提交，免得把别人刚改的盖掉。 */
export function hostPatch(before: Values, now: Values): HostPatch {
  const patch: HostPatch = {}
  for (const key of [
    'hostName',
    'address',
    'regionId',
    'securityZoneId',
    'topologyNodeId',
    'description',
  ] as const) {
    const next = now[key]?.trim() ?? ''
    if (next !== (before[key]?.trim() ?? '')) patch[key] = next
  }
  if ((now.labels ?? '').trim() !== (before.labels ?? '').trim())
    patch.labels = readLabels(now.labels).labels
  return patch
}

export function HostDrawer({
  env,
  host,
  master,
  topology,
  stale,
  onClose,
}: {
  env: string
  /** 不传是添加 */
  host?: Host
  master?: MasterDataItem[]
  topology?: TopologyNode[]
  stale?: boolean
  onClose: () => void
}) {
  const [form] = Form.useForm<Values>()
  const initial = initialValues(host, master)
  const locked = !!host && hasChannel(host)
  const save = useHostWrite(
    env,
    form,
    host ? 'edit' : 'create',
    async (v) => {
      if (host) {
        const patch = hostPatch(initial, v)
        if (Object.keys(patch).length) await updateHost(env, host, patch)
        return H.editDone(v.hostName.trim() || host.hostName)
      }
      const hostName = v.hostName.trim()
      const { labels } = readLabels(v.labels)
      await createHost(env, {
        hostName,
        address: v.address.trim(),
        lifecycleStatus: v.lifecycleStatus,
        ...(v.regionId && { regionId: v.regionId }),
        ...(v.securityZoneId && { securityZoneId: v.securityZoneId }),
        ...(v.topologyNodeId && { businessGroup: v.topologyNodeId }),
        ...(Object.keys(labels).length && { labels }),
        ...(v.description?.trim() && { description: v.description.trim() }),
      })
      return H.addDone(hostName)
    },
    onClose,
    stale,
  )
  const legacy = host && !host.topologyNodeId && host.businessGroup
  return (
    <FormDrawer
      open
      size={480}
      title={host ? H.editTitle(host.hostName) : H.addTitle}
      submitText={host ? msg.common.save : H.add}
      submitting={save.busy}
      onClose={save.close}
      onSubmit={() => form.submit()}
      dirty={save.dirty}
      extraFooter={save.error && <div className="min-w-0 flex-[0_0_100%]">{save.error}</div>}
    >
      <Form {...save.formProps} initialValues={initial}>
        <Form.Item
          name="hostName"
          label={F.hostName}
          extra={save.hasError('hostName') ? undefined : locked ? F.locked : M.nameHint}
          rules={[
            { required: true, whitespace: true, message: F.required(F.hostName) },
            { max: 32, message: M.nameLength },
            { pattern: /^[A-Za-z0-9_.-]+$/, message: M.nameError },
          ]}
        >
          <Input maxLength={32} autoFocus={!locked} spellCheck={false} disabled={locked} />
        </Form.Item>
        <Form.Item
          name="address"
          label={F.address}
          rules={[
            {
              required: true,
              validator: (_, v: string) =>
                isValidIpAddress(v ?? '')
                  ? Promise.resolve()
                  : Promise.reject(new Error(F.invalidIp)),
            },
          ]}
        >
          <Input maxLength={64} disabled={locked} />
        </Form.Item>
        {!host && (
          <Form.Item name="lifecycleStatus" label={F.lifecycle}>
            <Select
              options={(['active', 'maintenance', 'planned'] as const).map((value) => ({
                value,
                label: msg.assets.lifecycle[value],
              }))}
            />
          </Form.Item>
        )}
        <FormSection>{F.belonging}</FormSection>
        {legacy && <Notice type="warning">{F.legacyNode(legacy)}</Notice>}
        <Form.Item name="topologyNodeId" label={F.business}>
          <Select clearable searchable placeholder={F.none} options={topologyPlaces(topology)} />
        </Form.Item>
        <Form.Item
          name="regionId"
          label={F.region}
          extra={save.hasError('regionId') ? undefined : F.regionHelp}
        >
          <Select
            clearable
            searchable
            placeholder={F.auto}
            options={masterPlaces(master, 'region')}
          />
        </Form.Item>
        <Form.Item name="securityZoneId" label={F.zone}>
          <Select
            clearable
            searchable
            placeholder={F.auto}
            options={masterPlaces(master, 'zone')}
          />
        </Form.Item>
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
      </Form>
    </FormDrawer>
  )
}
