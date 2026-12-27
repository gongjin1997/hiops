import { ApiError, isApiError, type FieldError } from '@/lib/request/errors'
import type { DeployTemplate, TemplateStep } from '../api'
import { editableType } from '../stepInputs'
import M from './messages.json'

export const custom = (st: TemplateStep) => st.legacyCustom === true
export const containsCustom = (steps?: TemplateStep[]) => !!steps?.some(custom)
export const oldType = (st: TemplateStep) => custom(st) || !editableType(st.type)
export const blocked = (steps: TemplateStep[]) =>
  !steps.some((st) => !st.disable) || steps.some(oldType)
export type Removal = { baseVersion: string; baseRevision: string; removedLegacyStepKeys: string[] }

const explicit = (k: unknown): k is string =>
  typeof k === 'string' && !!k && k.trim() === k && !/\p{Cc}/u.test(k)
export function oldKeys(original: TemplateStep[]) {
  const keys = original.filter(custom).map((st) => st.key)
  return keys.every((k) => explicit(k) && original.filter((st) => st.key === k).length === 1)
    ? keys
    : undefined
}

export function removalIssues(
  source: DeployTemplate | undefined,
  steps: TemplateStep[],
  confirmed: string[],
): FieldError[] {
  const issues: FieldError[] = []
  const originals = source?.steps ?? []
  const keys = oldKeys(originals)
  if (!keys) return [{ field: 'steps', message: M.missing }]
  if (!keys.length && !confirmed.length && !containsCustom(steps)) return []
  if (
    !keys.length ||
    !source?.revision ||
    !source.version ||
    containsCustom(steps) ||
    keys.length !== confirmed.length ||
    keys.some((k, index) => k !== confirmed[index])
  )
    return [{ field: 'steps', message: M.blocked }]
  steps.forEach((step, index) => {
    const path = 'steps[' + index + '].'
    if (
      !explicit(step.key) ||
      keys.includes(step.key) ||
      steps.some((other, i) => i !== index && other.key === step.key)
    ) {
      issues.push({ field: path + 'key', message: M.badKeys })
    }
    if (step.dependsOn?.some((key) => keys.includes(key)))
      issues.push({ field: path + 'dependsOn', message: M.dependency })
  })
  return issues
}

export function removal(
  source: DeployTemplate | undefined,
  steps: TemplateStep[],
  confirmed: string[],
): Removal | undefined {
  const issues = removalIssues(source, steps, confirmed)
  if (issues.length) throw new Error(issues[0].message)
  if (!confirmed.length || !source?.revision) return
  return {
    baseRevision: source.revision,
    baseVersion: source.version,
    removedLegacyStepKeys: [...confirmed],
  }
}

// 拒绝位置使用原版本的下标，不能挂在已移位或新添加的步骤上。
export function legacyFailure(err: unknown, original: TemplateStep[]) {
  if (!isApiError(err)) return err
  const prior = err.fieldErrors.flatMap((f) => {
    const match = /^steps\[(\d+)\]\.type$/.exec(f.field)
    if (!match) return []
    const step = original[+match[1]]
    return step?.legacyCustom ? [M.deletion + ' ' + (+match[1] + 1) + ' · ' + step.key] : []
  })
  if (!prior.length) return err
  return new ApiError(err.status, [M.changed, ...prior].join(' '), '', {
    fields: [{ field: 'steps', message: M.changed }],
  })
}

export function checkRemoval(result: DeployTemplate, sent: TemplateStep[], request?: Removal) {
  if (!request) return result
  if (
    !Array.isArray(result.steps) ||
    result.steps.length !== sent.length ||
    result.steps.some((st, i) => custom(st) || st.key !== sent[i].key || st.type !== sent[i].type)
  )
    throw new Error(M.response)
  return result
}
