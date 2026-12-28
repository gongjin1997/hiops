import type { DeployStepType, TemplateParam } from '@/api/schema'
import type { FieldError } from '@/lib/request/errors'
import type { TemplateStep } from '../api'
import { accountIssue, passwordIssue } from './accounts'
import { fileAction, hostAction, object, secretAction, stepType } from './declarations'
import { fileIssues, variable } from './files'
import M from './messages.json'

function hosts(value: unknown, params: TemplateParam[]) {
  if (typeof value === 'string')
    return (
      params.filter((p) => p.key && p.type === 'host' && variable(p.key) === value).length === 1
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
  registry?: DeployStepType[],
  original: TemplateStep[] = [],
  component = false,
) {
  const errors: FieldError[] = []
  steps.forEach((st, i) => {
    const type = st.type
    const add = (key: string, message: string) =>
      errors.push({ field: 'steps[' + i + '].' + key, message })
    const declared = stepType(registry, type)
    if (!declared && (registry || hostAction(type))) return add('type', M.missing)
    if (!declared || !hostAction(type)) return
    const fields = declared.inputFields ?? []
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

/** 启用的步骤在本环境还不能执行的原因。 */
export function stepBlocked(step: TemplateStep, registry: DeployStepType[]) {
  if (step.disable) return undefined
  const type = stepType(registry, step.type)
  if (!type) return M.missing
  if (!type.available) return type.unavailableReason
  return step.config?.passwordSet
    ? type.inputFields?.find((f) => f.key === 'password')?.unavailableReason
    : undefined
}

export function group(type: string) {
  if (hostAction(type)) return fileAction(type) ? M.files : M.users
}
