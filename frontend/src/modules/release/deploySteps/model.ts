import type { FlowNode, FlowTemplateRow, ReleaseInput, ScheduleInput, ScheduleRecord } from '../api'
import { utf8Bytes } from '@/lib/utf8'
import { msg } from '@/i18n'
import { hasWorkflowCycle, isValidSlug, validReleaseName } from '../util'
import { inputs, message, sources, validId, validRelease, type Inputs } from './catalog'
import L from './messages.json'
import { MAX_RELEASE_NODES } from '../nodeLimit'

export type Bindings = ScheduleInput['bindings']
export type Binding = Bindings[string]
export const fields = ['artifactId', 'configVersionId', 'nodeIds'] as const
export const formats = ['executable', 'elasticsearch-tar', 'generic-tar'] as const
export const blank = (): ReleaseInput => ({
  name: '',
  application: '',
  artifactId: '',
  configVersionId: '',
  nodeIds: [],
})
const equalSet = (a: string[], b: string[]) =>
  Array.isArray(a) &&
  Array.isArray(b) &&
  JSON.stringify([...a].sort()) === JSON.stringify([...b].sort())
const validReleaseId = (id: string) => validId(id) && utf8Bytes(id) <= 128
const nodesOK = (ids: string[]) =>
  Array.isArray(ids) &&
  ids.length >= 1 &&
  ids.length <= MAX_RELEASE_NODES &&
  ids.every(validReleaseId) &&
  new Set(ids).size === ids.length
const supported = new Set([
  ...Object.keys(blank()),
  'packageFormat',
  'maxConcurrentDownloads',
  'maxConcurrentInstalls',
])
export function issue(r?: ReleaseInput) {
  // 名称和配置版本选填（R-10）：不填时发布按应用和版本命名，配置沿用上次成功发布的。
  if (!validReleaseName(r?.name)) return msg.release.releases.nameInvalid
  if (
    !r ||
    !validId(r.application) ||
    !isValidSlug(r.application) ||
    !validReleaseId(r.artifactId) ||
    (r.configVersionId && !validReleaseId(r.configVersionId))
  )
    return L.missing
  if (!nodesOK(r.nodeIds)) return L.nodes
  if (
    (r.packageFormat && !formats.includes(r.packageFormat)) ||
    Object.keys(r).some((k) => !supported.has(k)) ||
    [r.maxConcurrentDownloads, r.maxConcurrentInstalls].some(
      (n) => n !== undefined && (!Number.isSafeInteger(n) || n < 0),
    )
  )
    return L.failed
}

export function same(a: ReleaseInput, b?: ReleaseInput) {
  return (
    !!b &&
    (a.name ?? '') === (b.name ?? '') &&
    a.application === b.application &&
    a.artifactId === b.artifactId &&
    (a.configVersionId ?? '') === (b.configVersionId ?? '') &&
    equalSet(a.nodeIds, b.nodeIds) &&
    (a.packageFormat || '') === (b.packageFormat || '') &&
    (a.maxConcurrentDownloads ?? 0) === (b.maxConcurrentDownloads ?? 0) &&
    (a.maxConcurrentInstalls ?? 0) === (b.maxConcurrentInstalls ?? 0)
  )
}

export function graphOK(steps: FlowNode[]) {
  if (!Array.isArray(steps) || !steps.length || steps.length > 100) return false
  const keys = new Set(steps.map((s) => s.key))
  return (
    keys.size === steps.length &&
    steps.every(
      (s) =>
        validId(s.key) &&
        isValidSlug(s.key) &&
        Array.isArray(s.after) &&
        new Set(s.after).size === s.after.length &&
        s.after.every((key) => keys.has(key) && key !== s.key),
    ) &&
    !hasWorkflowCycle(steps)
  )
}

export function schedulable(t: FlowTemplateRow) {
  return (
    !!t.spec &&
    graphOK(t.spec.steps) &&
    t.spec.steps.every((s) =>
      s.kind === 'checkpoint' ? !s.release : s.kind === 'deploy' && !!s.release,
    )
  )
}
export function effective(t: FlowTemplateRow, bindings: Bindings) {
  if (!schedulable(t)) throw new Error(L.unsupported)
  const result = t.spec.steps
    .filter((s) => s.kind === 'deploy')
    .map((s) => {
      const patch = Object.hasOwn(bindings, s.key) ? bindings[s.key] : undefined
      if (
        Object.hasOwn(bindings, s.key) &&
        (!patch ||
          !Object.keys(patch).length ||
          Object.keys(patch).some((k) => !fields.some((f) => f === k)))
      )
        throw new Error(L.failed)
      // 覆盖的字段必须有值；想沿用上次成功发布的配置就不要覆盖配置版本。
      if (patch && Object.values(patch).some((v) => typeof v === 'string' && !validId(v)))
        throw new Error(L.missing)
      const release = { ...s.release!, ...patch }
      const problem = issue(release)
      if (problem) throw new Error(problem)
      return { key: s.key, release }
    })
  if (Object.keys(bindings).some((key) => !result.some((r) => r.key === key)))
    throw new Error(L.invalid)
  return result
}

export function sameBinding(a: Bindings, b: Bindings) {
  return (
    !!a &&
    !!b &&
    equalSet(Object.keys(a), Object.keys(b)) &&
    Object.keys(a).every((k) => {
      const x = a[k],
        y = b[k]
      return (
        !!x &&
        !!y &&
        equalSet(Object.keys(x), Object.keys(y)) &&
        x.artifactId === y.artifactId &&
        x.configVersionId === y.configVersionId &&
        ((!x.nodeIds && !y.nodeIds) || equalSet(x.nodeIds!, y.nodeIds!))
      )
    })
  )
}

export function receipt(env: string, input: ScheduleInput, record: ScheduleRecord, id?: string) {
  return (
    !!record &&
    validId(record.id) &&
    (!id || id === record.id) &&
    record.projectId === env &&
    record.name === input.name &&
    record.templateId === input.templateId &&
    record.revision === input.revision &&
    record.kind === input.kind &&
    record.localStart === input.localStart &&
    record.missedPolicy === input.missedPolicy &&
    record.timezone === input.timezone &&
    sameBinding(input.bindings, record.bindings)
  )
}

export async function recheck(env: string, rows: { release: ReleaseInput }[], signal: AbortSignal) {
  if (!rows.length) return
  const known = new Map<string, Inputs>()
  try {
    const base = await sources(env, signal)
    for (const { release: r } of rows) {
      if (signal.aborted || !base.apps.some((a) => a.id === r.application)) return L.invalid
      if (!known.has(r.application))
        known.set(r.application, await inputs(env, signal, r.application))
      if (!validRelease(r, base, known.get(r.application)!)) return L.invalid
    }
  } catch (e) {
    return message(e)
  }
}

export function sameSteps(a: FlowNode[], b: FlowNode[]) {
  return (
    !!b &&
    a.length === b.length &&
    a.every(
      (s, i) =>
        s.key === b[i]?.key &&
        s.kind === b[i]?.kind &&
        equalSet(s.after ?? [], b[i].after ?? []) &&
        (s.release ? same(s.release, b[i].release) : !b[i].release) &&
        s.deliveryProjectId === b[i].deliveryProjectId,
    )
  )
}
