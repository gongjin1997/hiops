// 添加、编辑主机。编辑只提交改过的字段；接入了 hiops-agent 的主机，名称和 IP 不能改。
import { useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { ApiError, isApiError } from '@/lib/request/errors'
import { msg } from '@/i18n'
import { Button, Notice, Form, FormEditor, FormSection, Input, Select, Textarea } from '@/kit'
import { statusOptions } from '@/lib/status'
import {
  assetKeys,
  createHost,
  hostQuery,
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
// 只把可编辑字段的校验提示放进表单，隐藏字段和原始输入不回显。
function validationError(error: ApiError) {
  const identity = new Set<string>([F.taken, F.planned, F.locked, F.nameError, F.invalidIp])
  const messages = new Map([
    ['hostName', F.checkName],
    ['address', F.checkIp],
    ['labels', F.labelsHelp],
    ['topologyNodeId', F.checkPlace],
    ['regionId', F.checkPlace],
    ['securityZoneId', F.checkPlace],
    ['description', F.invalid],
    ['lifecycleStatus', F.invalid],
  ])
  const fields = error.fieldErrors.map(({ field, message }) => ({
    field: messages.has(field) ? field : '',
    message:
      (field === 'hostName' || field === 'address') && identity.has(message)
        ? message
        : (messages.get(field) ?? F.invalid),
  }))
  return new ApiError(422, F.invalid, error.code, { fields })
}

export function HostDrawer({
  env,
  host,
  onEnroll,
  onClose,
}: {
  env: string
  /** 不传是添加 */
  host?: Host
  /** 刚添加的主机还没有接入，成功提示里带上这一步；不能接入的人不传 */
  onEnroll?: (host: Host) => void
  onClose: () => void
}) {
  const [form] = Form.useForm<Values>()
  const initial = valuesOf(host)
  const locked = !!host?.nodeId
  const client = useQueryClient()
  const [issue, setIssue] = useState<'changed' | 'readError'>()
  const refresh = async () => {
    if (!host) return
    try {
      const fresh = await client.fetchQuery({
        ...hostQuery(env, host.id),
        retry: false,
        staleTime: 0,
      })
      setIssue(fresh.revision === host.revision ? undefined : 'changed')
      void client.invalidateQueries({ queryKey: assetKeys.hosts(env), exact: true })
    } catch {
      setIssue('readError')
    }
  }
  return (
    <FormEditor
      title={host ? H.editTitle(host.hostName) : H.add}
      submitText={host ? msg.common.save : msg.common.add}
      form={form}
      initial={initial}
      save={async (v) => {
        if (issue) throw new Error(F[issue])
        const patch = patchOf(initial, v)
        try {
          if (host) return Object.keys(patch).length ? await updateHost(env, host, patch) : host
          return await createHost(env, {
            ...patch,
            hostName: v.hostName.trim(),
            address: v.address.trim(),
            lifecycleStatus: v.lifecycleStatus,
          })
        } catch (error) {
          if (isApiError(error) && error.status === 422) throw validationError(error)
          if (
            !isApiError(error) ||
            error.kind === 'conflict' ||
            error.status === 0 ||
            error.status >= 500
          )
            await refresh()
          throw error
        }
      }}
      saved={(saved) => {
        if (host) return H.editDone(saved.hostName)
        const content = H.addDone(saved.hostName)
        return onEnroll && saved.lifecycleStatus !== 'retired'
          ? { content, action: { label: H.enrollOne, onClick: () => onEnroll(saved) } }
          : content
      }}
      onSaved={(saved) => {
        if (saved !== host) void client.invalidateQueries({ queryKey: assetKeys.all(env) })
      }}
      onClose={onClose}
    >
      {issue && (
        <Notice
          type="warning"
          action={
            issue === 'readError' && (
              <Button size="sm" variant="outline" onClick={() => void refresh()}>
                {msg.common.retry}
              </Button>
            )
          }
        >
          {F[issue]}
        </Notice>
      )}
      <Form.Item
        name="hostName"
        label={H.cols.name}
        extra={locked ? F.locked : F.nameHint}
        rules={[
          { required: true, whitespace: true, message: F.nameRequired },
          { pattern: /^[\w.-]*$/, message: F.nameError },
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
