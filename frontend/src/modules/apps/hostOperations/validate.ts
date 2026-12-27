import type { FieldError } from '@/lib/request/errors'
import type { StepTypeDescriptor, TemplateParam, TemplateStep } from '../api'
import { editableType } from '../stepInputs'
import { paramKind } from '../parameters'
import { accountIssue, passwordIssue } from './accounts'
import { fileAction, hostAction, object, secretAction, unique } from './declarations'
import { fileIssues, variable } from './files'
import M from './messages.json'

function hosts(value: unknown, params: TemplateParam[]) {
  if (typeof value === 'string')
    return (
      params.filter((p) => p.key && paramKind(p) === 'host' && variable(p.key) === value).length ===
      1
    )
  return (
    Array.isArray(value) &&
    value.length > 0 &&
    value.every(
      (v) =>
        typeof v === 'string' &&
        v.trim() &&
        v === v.trim() &&
        !v.includes('${') &&
        !/\p{Cc}/u.test(v),
    )
  )
}

export function hostIssues(
  steps: TemplateStep[],
  params: TemplateParam[],
  registry?: StepTypeDescriptor[],
  original: TemplateStep[] = [],
  component = false,
) {
  const errors: FieldError[] = []
  steps.forEach((st, i) => {
    const type = st.type
    const add = (key: string, message: string) =>
      errors.push({ field: 'steps[' + i + '].' + key, message })
    if (st.legacyCustom) return add('type', M.retired)
    if (
      (!editableType(type) && type !== 'common') ||
      registry?.some((d) => d.type === type && d.deprecated)
    )
      return add('type', M.retired)
    if (!hostAction(type)) return
    const fields = unique(registry, type)?.inputFields
    if (!fields) return add('type', M.missing)
    const policy = st.policy
    if (
      policy?.retryCount ||
      policy?.failureTolerancePercent ||
      (policy?.onFailure && policy.onFailure !== 'fail')
    ) {
      add('policy.retryCount', M.badPolicy)
    }
    const timeout = policy?.timeoutSeconds ?? 300
    if (!Number.isInteger(timeout) || timeout < 1 || timeout > 9999)
      add('policy.timeoutSeconds', M.timeout)
    const cfg = st.config
    if (
      !object(cfg) ||
      Object.keys(cfg).some(
        (k) =>
          !(k === 'passwordSet' && secretAction(type) && cfg[k] === true) &&
          (k === 'password' || !fields.some((f) => f.key === k)),
      )
    )
      return add('config', M.shape)
    if (!hosts(cfg.hosts, params)) add('config.hosts', M.host)
    if (
      typeof cfg.execUser !== 'string' ||
      !/^([A-Za-z_][A-Za-z0-9_.-]{0,31}|[0-9]{1,10})$/.test(cfg.execUser)
    )
      add('config.execUser', M.account)
    for (const field of fields) {
      const key = field.key
      if (key === 'hosts' || key === 'execUser') continue
      if (key === 'fileParams') {
        for (const issue of fileIssues(type, cfg.fileParams, field.fields ?? [], params))
          add('config.' + issue.path, issue.message)
        continue
      }
      const reason =
        key === 'password'
          ? passwordIssue(st, original, component, !!field.unavailableReason)
          : accountIssue(key, cfg[key], field.required)
      if (reason) add('config.' + (reason === M.change ? 'groupName' : key), reason)
    }
  })
  return errors
}

export function unavailable(steps: TemplateStep[], registry?: StepTypeDescriptor[]) {
  return steps.some((st) => {
    if (
      st.legacyCustom ||
      !editableType(st.type) ||
      registry?.some((d) => d.type === st.type && d.deprecated)
    )
      return true
    if (st.disable || !hostAction(st.type)) return false
    const d = unique(registry, st.type)
    return (
      d?.available !== true ||
      (!!st.config?.passwordSet &&
        d.inputFields?.some((f) => f.key === 'password' && f.unavailableReason))
    )
  })
}

export function group(type: string) {
  if (hostAction(type)) return fileAction(type) ? M.files : M.users
}
