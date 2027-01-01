import { useEffect, useRef, useState } from 'react'

import type { PlanningService } from '@/api/schema'
import { msg } from '@/i18n'
import { HostPicker } from '@/domain/HostPicker/HostPicker'
import { useGroupMembers } from '@/lib/query/hosts'
import { groupHint } from './BindingHosts'
import { errorText, useAction } from '@/lib/query/action'
import { isApiError } from '@/lib/request/errors'
import { formatTime } from '@/lib/format'
import {
  planInvalidations,
  saveSitePlan,
  useDeliveryParamHistory,
  type ServiceBinding,
} from '../api'
import {
  quantities,
  readSpec,
  resourceSummary,
  UNIT_NAMES,
  specRevisions,
  specErrors,
  writeSpec,
  type SpecErrors,
  type SpecValues,
} from '../specFields'
import L from '../planMessages.json'
import {
  Button,
  Disclosure,
  errorContent,
  Form,
  FormDrawer,
  Input,
  Notice,
  NumberInput,
  RadioGroup,
  Select,
} from '@/kit'

const P = msg.delivery.params
const unitOption = (value: string) => ({ value, label: UNIT_NAMES[value] })
const cpu = ['m', 'core'].map(unitOption)
const memory = ['Mi', 'Gi'].map(unitOption)

export interface SpecDraft {
  targetKind: 'host' | 'container'
  selectable?: boolean
  projectId?: string
  env: string
  product: string
  versionId: string
  serviceName: string
  current?: ServiceBinding
  defaults?: Record<string, string>
  defaultReplicas?: number
}

export function ServicePlanEditor({
  draft,
  groups,
  close,
  stale: changedPlan,
  unplanned,
}: {
  unplanned: PlanningService[]
  draft: SpecDraft
  groups?: { value: string; label: string }[]
  close: () => void
  stale: boolean
}) {
  const { env, product, versionId, serviceName, current, defaults } = draft
  const useDefaults =
    !Object.keys(current?.spec ?? {}).length && !!Object.keys(defaults ?? {}).length
  const original = (useDefaults ? defaults : current?.spec) ?? {}
  const initial = readSpec(original)
  const count = current?.replicas || draft.defaultReplicas || 1
  const initialMode = draft.targetKind
  const [choice, setChoice] = useState(initialMode)
  const host = choice === 'host'
  const [others, setOthers] = useState<string[]>([])
  const available = new Map(
    unplanned
      .filter((svc) => svc.name !== serviceName && (svc.targetKind === choice || svc.selectable))
      .map((svc) => [svc.name, svc]),
  )
  const stale = changedPlan || others.some((name) => !available.has(name))
  function chooseOthers(names: string[]) {
    setOthers(names)
    setDirty(true)
    setError('')
  }
  const [bindingHosts, setBindingHosts] = useState<string[]>(current?.hosts ?? [])
  const [advanced, setAdvanced] = useState(false)
  const [form] = Form.useForm<
    SpecValues & { replicas: number; port?: number; dynamicGroupId?: string }
  >()
  const pickedGroup = Form.useWatch('dynamicGroupId', form)
  const groupMembers = useGroupMembers(env, host && groups ? pickedGroup : undefined)
  const [revision, setRevision] = useState('')
  const [loadHistory, setLoadHistory] = useState(false)
  const history = useDeliveryParamHistory(
    env,
    { product, category: 'spec', key: L.resourceKey, serviceName },
    loadHistory,
  )
  const options = specRevisions(history.data?.items ?? [], env, product, serviceName)
  const fields = Form.useWatch([], form)
  const preview = fields ? writeSpec(original, fields) : undefined
  const quota =
    preview && !Object.keys(preview.errors).length && fields?.replicas
      ? resourceSummary(Object.keys(preview.spec).length ? preview.spec : defaults, fields.replicas)
      : ''
  const [dirty, setDirty] = useState(false)
  const [error, setError] = useState('')
  const locked = useRef(false)
  const save = useAction(
    (bindings: ServiceBinding[]) =>
      saveSitePlan(env, { product, versionId, projectId: draft.projectId, bindings }),
    {
      invalidate: planInvalidations(env, product, draft.projectId),
      success: P.saved,
      errorToast: false,
      form,
      fieldMap: (field) => /^bindings\[0\]\.(port|replicas|dynamicGroupId)$/.exec(field)?.[1],
      onSuccess: close,
    },
  )
  // 请求失败回调执行时输入框可能仍禁用，等表单恢复后再滚动并聚焦。
  const [firstIssue, setFirstIssue] = useState<{ name: keyof SpecErrors }>()
  useEffect(() => {
    if (!firstIssue || save.isPending) return
    form.scrollToField(firstIssue.name, { block: 'nearest', focus: true })
  }, [firstIssue, form, save.isPending])
  const report = (errors: SpecErrors, summary = '') => {
    setError(summary)
    form.setFields(quantities.map((f) => ({ name: f.name, errors: errors[f.name] ?? [] })))
    const first = quantities.find((f) => errors[f.name]?.length)
    if (first) setAdvanced(true)
    setFirstIssue(first && { name: first.name })
  }
  const submit = () => {
    if (locked.current || stale) return
    const { spec, errors, changed } = writeSpec(original, form.getFieldsValue())
    if (Object.keys(errors).length) {
      report(errors)
      return
    }
    const replicas = form.getFieldValue('replicas')
    if (!Number.isInteger(replicas) || replicas < 1 || replicas > 256) {
      form.setFields([{ name: 'replicas', errors: [L.countInvalid] }])
      return
    }
    const port = host ? form.getFieldValue('port') || 0 : 0
    const group = host ? form.getFieldValue('dynamicGroupId') || '' : ''
    const hosts = host ? bindingHosts : []
    const sameTarget =
      current &&
      initialMode === choice &&
      (current.port || 0) === port &&
      (current.dynamicGroupId || '') === group &&
      JSON.stringify(current.hosts ?? []) === JSON.stringify(hosts)
    if (others.length && host && !hosts.length && !group) {
      report({}, L.batchNeedsHosts)
      return
    }
    if (!others.length && sameTarget && !changed && count === replicas) {
      close()
      return
    }
    locked.current = true
    report({})
    // 仅共用目标。端口、容量和资源规格均属于各自的服务。
    const bindings: ServiceBinding[] = [
      {
        createOnly: current ? undefined : true,
        id: current?.id,
        updatedAt: current?.updatedAt,
        product,
        serviceName,
        targetKind: host ? 'host' : 'container',
        replicas,
        spec: useDefaults && !changed ? {} : spec,
        hosts,
        port,
        dynamicGroupId: group,
      },
    ]
    for (const name of others) {
      bindings.push({
        serviceName: name,
        targetKind: choice,
        hosts,
        dynamicGroupId: group,
        replicas: available.get(name)?.defaultReplicas || 1,
        createOnly: true,
      })
    }
    save.mutate(bindings, {
      onError: (err) => {
        if (isApiError(err) && err.status === 409) {
          report({}, L.stale)
          return
        }
        const fields = isApiError(err) && err.status === 422 ? err.fieldErrors : []
        const { errors, other } = specErrors(fields)
        report(errors, fields.length ? other.join(msg.common.listSep) : errorText(err))
      },
      onSettled: () => {
        locked.current = false
      },
    })
  }

  return (
    <FormDrawer
      open
      title={P.bindingTitle(serviceName)}
      size={720}
      submitting={save.isPending}
      dirty={dirty}
      error={stale ? L.stale : error}
      onClose={close}
      onSubmit={submit}
      submitDisabled={stale}
    >
      <Form
        form={form}
        initialValues={{
          ...initial,
          replicas: count,
          port: current?.port || undefined,
          dynamicGroupId: current?.dynamicGroupId || undefined,
        }}
        disabled={save.isPending || stale}
        onValuesChange={(delta) => {
          setDirty(true)
          setRevision('')
          setError('')
          const changed = quantities.find((f) => f.name in delta || f.unit in delta)
          if (changed) form.setFields([{ name: changed.name, errors: [] }])
        }}
      >
        <div className="flex flex-col gap-3">
          {draft.selectable && (
            <Form.Item label={P.targetKind}>
              <RadioGroup
                aria-label={P.targetKind}
                value={choice}
                disabled={save.isPending || stale}
                options={[
                  { value: 'host', label: msg.delivery.versions.mode.host },
                  { value: 'container', label: msg.delivery.versions.mode.container },
                ]}
                onChange={(v) => {
                  setChoice(v === 'host' ? 'host' : 'container')
                  chooseOthers([])
                }}
              />
            </Form.Item>
          )}
          {host && (
            <>
              <Form.Item label={P.hosts}>
                <HostPicker
                  env={env}
                  value={bindingHosts}
                  onChange={(hosts) => {
                    setBindingHosts(hosts)
                    setDirty(true)
                  }}
                  valueKey="hostName"
                />
              </Form.Item>
              <Form.Item
                name="dynamicGroupId"
                label={P.group}
                extra={
                  groupMembers.error ? (
                    <Notice type="error">{errorContent(groupMembers.error)}</Notice>
                  ) : groupMembers.isLoading ? (
                    msg.common.loading
                  ) : (
                    groupHint(groupMembers.data?.map((h) => h.hostName))
                  )
                }
              >
                <Select clearable searchable disabled={!groups} options={groups ?? []} />
              </Form.Item>
              <Form.Item name="port" label={P.port} extra={P.portHint}>
                <NumberInput min={1} max={65535} clampOnBlur={false} />
              </Form.Item>
            </>
          )}
          {available.size > 0 && (
            <Form.Item label={L.batchTargets} extra={host ? L.batchHosts : L.batchContainers}>
              <div className="flex items-center gap-2">
                <div className="min-w-0 flex-1">
                  <Select<string>
                    multiple
                    maxTags={3}
                    searchable
                    clearable
                    aria-label={L.batchTargets}
                    value={others}
                    options={Array.from(available.keys(), (name) => ({ value: name, label: name }))}
                    disabled={save.isPending || stale}
                    onChange={chooseOthers}
                  />
                </div>
                <Button
                  variant="outline"
                  size="sm"
                  disabled={save.isPending || stale || others.length === available.size}
                  onClick={() => chooseOthers([...available.keys()])}
                >
                  {msg.delivery.scene.selectAll}
                </Button>
              </div>
            </Form.Item>
          )}
          <Form.Item name="replicas" label={P.replicas} rules={[{ required: true }]}>
            <NumberInput min={1} max={256} clampOnBlur={false} />
          </Form.Item>
          <Disclosure label={P.spec} open={advanced} onOpenChange={setAdvanced}>
            <Form.Item
              label={L.revision}
              htmlFor="specRevision"
              extra={
                history.isError
                  ? L.historyError
                  : history.data?.nextCursor
                    ? L.revisionLimit
                    : L.revisionHelp
              }
            >
              <Select
                id="specRevision"
                value={revision}
                loading={history.isFetching}
                onOpenChange={(open) => {
                  if (open) setLoadHistory(true)
                }}
                options={[
                  { value: '', label: L.current },
                  ...options.map((r) => ({
                    value: r.id,
                    label: [
                      formatTime(r.createdAt),
                      r.id.slice(0, 8),
                      P.replicas + ' ' + r.replicas,
                    ].join(msg.common.titleSep),
                  })),
                ]}
                onChange={(id) => {
                  const chosen = options.find((r) => r.id === id)
                  if (id && !chosen) return
                  setRevision(id)
                  if (chosen) setDirty(true)
                  report({})
                  form.setFieldsValue({
                    ...(chosen ? readSpec(chosen.spec) : initial),
                    replicas: chosen?.replicas ?? count,
                  })
                }}
              />
            </Form.Item>
            {quota && <Notice>{L.total + msg.common.titleSep + quota}</Notice>}
            {useDefaults && !revision && <Notice>{L.defaults}</Notice>}
            {quantities.map((f) => {
              const mem = f.initial === 'Gi'
              return (
                <Form.Item key={f.name} label={f.label} forField={f.name}>
                  <div className="flex items-center gap-2">
                    <Form.Item name={f.name} noStyle>
                      <Input
                        inputMode="decimal"
                        autoComplete="off"
                        aria-label={f.label}
                        onEnter={submit}
                      />
                    </Form.Item>
                    <div className={mem ? 'w-[6.5rem]' : 'w-[7.5rem]'}>
                      <Form.Item name={f.unit} noStyle>
                        <Select aria-label={f.label + L.unit} options={mem ? memory : cpu} />
                      </Form.Item>
                    </div>
                  </div>
                </Form.Item>
              )
            })}
          </Disclosure>
        </div>
      </Form>
    </FormDrawer>
  )
}
