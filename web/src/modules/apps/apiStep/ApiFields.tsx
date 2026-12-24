import { useLayoutEffect, useRef, useState } from 'react'

import { Link } from '@/lib/router'
import { msg } from '@/i18n'
import type { TemplateParam, TemplateStep } from '../api'
import { fieldError, type Issue } from '../stepInputs'
import { authLabels, matchRule, type Rule } from './rules'
import {
  bodyFormat,
  methods,
  references,
  requestData,
  usesSensitive,
  type RequestData,
} from './input'
import type { ApiStepState } from './useApiStep'
import { InsertRef, RequestRows } from './RequestRows'
import L from './messages.json'
import { RawJson } from './rawJson/RawJson'
import J from './rawJson/messages.json'
import {
  Button,
  Field,
  Hint,
  Input,
  Notice,
  NumberInput,
  SectionTitle,
  Segmented,
  Select,
  useConfirm,
} from '@/kit'

type Props = {
  state: ApiStepState
  step: TemplateStep
  params: TemplateParam[]
  issues: Issue[]
  update: (config: RequestData) => void
}
const formats = [
  { value: 'none', label: L.noBody },
  { value: 'json', label: L.json },
  { value: 'form', label: L.form },
]

export function RuleActions({ state }: { state: ApiStepState }) {
  if (!state.canRead || !state.canWrite) return null
  return (
    <div className="flex flex-wrap items-center gap-2">
      <Button variant="link" loading={state.loading} onClick={state.retry}>
        {L.refresh}
      </Button>
      {state.manage && (
        <Link to={state.manage} target="_blank" rel="noopener noreferrer">
          {L.manage}
        </Link>
      )}
    </div>
  )
}

export function ApiFields({ state, step, params, issues, update }: Props) {
  const confirm = useConfirm()
  const [refused, setRefused] = useState(false)
  const data = requestData(step, state.component)
  const guard = state.guard(step)
  const current = useRef<RequestData | undefined>(undefined)
  useLayoutEffect(() => {
    current.current = guard ? undefined : data
    return () => {
      current.current = undefined
    }
  }, [data, guard])
  if (!data || guard)
    return (
      <Notice type="warning" action={<RuleActions state={state} />}>
        {guard ?? L.legacy}
      </Notice>
    )

  const patch = (next: Partial<RequestData>) => {
    if (current.current !== data) return
    const updated = { ...data, ...next }
    if (updated.body === undefined) delete updated.body
    if (updated.bodyFields === undefined) delete updated.bodyFields
    if (usesSensitive(updated)) {
      setRefused(true)
      return
    }
    setRefused(false)
    update(updated)
  }
  const format = bodyFormat(data)
  const { rule, error } = matchRule(state.rules, data.apiUrl)
  const mismatch =
    !!rule &&
    ((!!data.ruleId && data.ruleId !== rule.id) ||
      (!!data.authType && data.authType !== rule.authType))
  const available = state.rules.filter((r) => r.usable)
  const chosen = available.find((r) => r.id === data.ruleId)
  const ruleIssue = fieldError(issues, 'ruleId', 'authType')
  const address = fieldError(issues, 'apiUrl') || (data.apiUrl && error) || undefined
  const selectRule = async (item: Rule) => {
    const replace = !!data.apiUrl && rule?.id !== item.id
    if (
      (replace || mismatch || (data.ruleId && data.ruleId !== item.id)) &&
      !(await confirm({
        title: L.change,
        content: (
          <>
            {replace && L.replaceUrl}
            {L.changeInfo}
          </>
        ),
        okText: L.confirm,
        warning: true,
      }))
    )
      return
    patch({
      apiUrl: !data.apiUrl || replace ? item.httpsPrefix : data.apiUrl,
      authType: item.authType,
      ruleId: item.id,
    })
  }
  const changeFormat = async (next: RequestData['bodyFormat'], method = data.apiType) => {
    if (data.body) {
      if (
        !(await confirm({
          title: J.clear,
          content: J.clearInfo,
          okText: L.confirm,
          cancelText: L.keep,
          warning: true,
        }))
      )
        return
      patch({ apiType: method, bodyFormat: next, body: undefined })
      return
    }
    if (next === 'none' && data.bodyFields?.length) {
      if (
        !(await confirm({
          title: L.bodyClear,
          content: L.bodyExplain,
          okText: L.confirm,
          cancelText: L.keep,
          warning: true,
        }))
      )
        return
    }
    patch({
      apiType: method,
      bodyFormat: next,
      bodyFields: next === 'none' ? undefined : data.bodyFields,
    })
  }
  const configError = fieldError(
    issues,
    'config',
    'type',
    'execMachine',
    'outParam',
    'authMigrationStatus',
  )
  const rows = { data, params, issues, patch }
  return (
    <div className="flex flex-col gap-4" data-api-request="" data-field="config">
      <Notice>
        {L.scope} {L.privacy}
      </Notice>
      {refused && <Notice type="error">{L.protected}</Notice>}
      {configError && <Notice type="error">{configError}</Notice>}
      <div data-field="execMachine">
        <Field label={L.side}>
          <Segmented
            aria-label={L.side}
            value="local"
            options={[
              { label: L.local, value: 'local' },
              { label: L.remote, value: 'remote', disabled: true },
            ]}
          />
        </Field>
      </div>
      <div data-field="ruleId">
        <Field label={L.rule} error={ruleIssue || (mismatch ? L.changed : undefined)}>
          <Select
            aria-label={L.rule}
            className="w-full"
            placeholder={L.choose}
            searchable
            value={chosen?.id}
            options={available.map((item) => ({
              value: item.id,
              label: [item.name, authLabels[item.authType], item.httpsPrefix].join(
                msg.common.titleSep,
              ),
            }))}
            onSelect={(id) => {
              const next = available.find((item) => item.id === id)
              if (next) void selectRule(next)
            }}
          />
          <RuleActions state={state} />
        </Field>
      </div>
      <div data-field="apiUrl">
        <Field label={L.url} required error={address}>
          <Input
            aria-label={L.url}
            autoComplete="off"
            spellCheck={false}
            value={data.apiUrl}
            onChange={(e) => patch({ apiUrl: e.target.value })}
          />
          <InsertRef
            name={L.url}
            options={references(params, data.receiveParams)}
            append={(ref) => patch({ apiUrl: data.apiUrl + ref })}
          />
          {rule && !address && !ruleIssue && (
            <div className="flex flex-wrap items-center gap-2">
              <Hint>
                {data.apiUrl.includes('${') ? L.preMatch : L.match} · {rule.name} · {L.auth}{' '}
                {authLabels[rule.authType]}
              </Hint>
            </div>
          )}
          {rule && mismatch && (
            <Button variant="outline" size="sm" onClick={() => void selectRule(rule)}>
              {L.useMatch}
            </Button>
          )}
        </Field>
      </div>
      <div className="grid grid-cols-12 gap-x-6 gap-y-5">
        <div className="col-span-12 min-w-0 lg:col-span-6">
          <div data-field="apiType">
            <Field label={L.method} required error={fieldError(issues, 'apiType')}>
              <Select
                aria-label={L.method}
                className="w-full"
                value={data.apiType}
                options={methods.map((value) => ({ value, label: value }))}
                onChange={(method) =>
                  method === 'GET' ? void changeFormat('none', method) : patch({ apiType: method })
                }
              />
            </Field>
          </div>
        </div>
        <div className="col-span-12 min-w-0 lg:col-span-6">
          <div data-field="timeoutSeconds">
            <Field label={L.timeout} error={fieldError(issues, 'timeoutSeconds')}>
              <NumberInput
                aria-label={L.timeout}
                className="w-full"
                placeholder={L.defaultTimeout}
                value={data.timeoutSeconds ?? null}
                onChange={(value) => patch({ timeoutSeconds: value ?? undefined })}
              />
            </Field>
          </div>
        </div>
      </div>
      <RequestRows {...rows} block="receiveParams" />
      <RequestRows {...rows} block="header" />
      <div data-field="bodyFormat">
        <Field label={L.format} error={fieldError(issues, 'bodyFormat')}>
          <Segmented
            aria-label={L.format}
            value={format}
            options={formats.map((o) => ({
              ...o,
              disabled: data.apiType === 'GET' && o.value !== 'none',
            }))}
            onChange={(v) => void changeFormat(v as RequestData['bodyFormat'])}
          />
        </Field>
      </div>
      {format !== 'none' && <RequestRows {...rows} block="bodyFields" />}
      {!state.component && data.apiType !== 'GET' && (
        <RawJson
          data={data}
          matched={!!rule && !mismatch}
          apply={(body) => patch({ bodyFormat: 'json', body, bodyFields: undefined })}
          table={() => void changeFormat('json')}
        />
      )}
      <SectionTitle>{L.response}</SectionTitle>
      <div data-field="successCode">
        <Field label={L.successCode} error={fieldError(issues, 'successCode')}>
          <Input
            aria-label={L.successCode}
            inputMode="numeric"
            placeholder={L.defaultCode}
            value={data.successCode ?? ''}
            onChange={(e) => patch({ successCode: e.target.value || undefined })}
          />
        </Field>
      </div>
      <RequestRows {...rows} block="successTexts" />
      <Hint>{L.matchAll}</Hint>
    </div>
  )
}
