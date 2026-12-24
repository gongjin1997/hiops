import { useEffect, useRef, useState } from 'react'

import { msg } from '@/i18n'
import { errorText, useAction } from '@/lib/query/action'
import { isApiError } from '@/lib/request/errors'
import { formatTime } from '@/lib/format'
import { saveSitePlan, useResourceHistory, type ServiceBinding } from '../api'
import {
  quantities,
  readSpec,
  resourceSummary,
  specRevisions,
  specErrors,
  writeSpec,
  type SpecErrors,
  type SpecValues,
} from '../specFields'
import L from '../planMessages.json'
import { Form, FormDrawer, Input, Notice, NumberInput, Select, useConfirm } from '@/kit'

const P = msg.delivery.params
const cpu = [
  { value: 'm', label: P.unitMilli },
  { value: 'core', label: P.unitCore },
]
const memory = [
  { value: 'Mi', label: 'Mi' },
  { value: 'Gi', label: 'Gi' },
]

export interface SpecDraft {
  env: string
  product: string
  versionId: string
  serviceName: string
  current?: ServiceBinding
  defaults?: Record<string, string>
  defaultReplicas?: number
}

export function SpecEditor({
  draft,
  close,
  stale,
}: {
  draft: SpecDraft
  close: () => void
  stale: boolean
}) {
  const { env, product, versionId, serviceName, current, defaults } = draft
  const useDefaults =
    !Object.keys(current?.spec ?? {}).length && !!Object.keys(defaults ?? {}).length
  const original = (useDefaults ? defaults : current?.spec) ?? {}
  const initial = readSpec(original)
  const invalidInput = quantities.some(
    (f) => initial[f.name] == null && f.keys.some((k) => original[k]?.trim()),
  )
  const count = current?.replicas || draft.defaultReplicas || 1
  const [form] = Form.useForm<SpecValues & { replicas: number }>()
  const [revision, setRevision] = useState('')
  const [loadHistory, setLoadHistory] = useState(false)
  const history = useResourceHistory(env, serviceName, L.resourceKey, loadHistory)
  const options = specRevisions(history.data?.items ?? [], env, product, serviceName)
  const fields = Form.useWatch([], form)
  const preview = fields ? writeSpec(original, fields) : undefined
  const quota =
    preview && !Object.keys(preview.errors).length && fields?.replicas
      ? resourceSummary(Object.keys(preview.spec).length ? preview.spec : defaults, fields.replicas)
      : ''
  const [dirty, setDirty] = useState(false)
  const [error, setError] = useState('')
  const confirm = useConfirm()
  const locked = useRef(false)
  const save = useAction(
    (binding: ServiceBinding) => saveSitePlan(env, { product, versionId, bindings: [binding] }),
    {
      invalidate: [
        [env, 'delivery', 'site-plan', product],
        [env, 'delivery', 'param-history'],
      ],
      success: P.saved,
      errorToast: false,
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
    setFirstIssue(first && { name: first.name })
  }
  const submit = async () => {
    if (locked.current || stale) return
    const { spec, errors, clear, changed } = writeSpec(original, form.getFieldsValue())
    if (Object.keys(errors).length) {
      report(errors)
      return
    }
    const replicas = form.getFieldValue('replicas')
    if (!Number.isInteger(replicas) || replicas < 1 || replicas > 256) {
      form.setFields([{ name: 'replicas', errors: [L.countInvalid] }])
      return
    }
    if (useDefaults && !changed && count === replicas) {
      close()
      return
    }
    locked.current = true
    if (
      clear.length &&
      !(await confirm({
        title: L.clearTitle,
        content: L.clearInfo + ' ' + clear.join(msg.common.listSep),
        okText: L.clearConfirm,
        warning: true,
      }))
    ) {
      locked.current = false
      return
    }
    report({})
    save.mutate(
      {
        ...(current ?? { targetEnvironment: '', hosts: [] }),
        product,
        serviceName,
        replicas,
        spec,
      },
      {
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
      },
    )
  }

  return (
    <FormDrawer
      open
      title={P.spec + msg.common.titleSep + serviceName}
      size={480}
      submitting={save.isPending}
      dirty={dirty}
      error={stale ? L.stale : error}
      onClose={close}
      onSubmit={() => void submit()}
    >
      <Form
        form={form}
        initialValues={{ ...initial, replicas: count }}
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
                setDirty(!!chosen)
                report({})
                form.setFieldsValue({
                  ...(chosen ? readSpec(chosen.spec) : initial),
                  replicas: chosen?.replicas ?? count,
                })
              }}
            />
          </Form.Item>
          <Form.Item name="replicas" label={P.replicas} rules={[{ required: true }]}>
            <NumberInput min={1} max={256} clampOnBlur={false} />
          </Form.Item>
          {quota && <Notice>{L.total + msg.common.titleSep + quota}</Notice>}
          {invalidInput && <Notice type="warning">{L.invalidStored}</Notice>}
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
                      onEnter={() => void submit()}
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
        </div>
      </Form>
    </FormDrawer>
  )
}
