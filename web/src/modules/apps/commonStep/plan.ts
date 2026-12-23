import type { StepTypeDescriptor, TemplateParam, TemplateStep } from '../api'
import { secret, sensitiveKey } from '../apiStep/rules'
import { declaredFields, text } from '../stepInputs'
import { object, readCommon, type Fields, type Parsed } from './read'
import L from './messages.json'

const placeholder = '[{"hostName":"default","ip":"default"}]'
const metadata = [
  'stepId',
  'id',
  'description',
  'descInfo',
  'stepDesc',
  'position',
  'isError',
  'updatedAt',
  'createdAt',
]
const standard = ['key', 'disable', 'dependsOn', 'policy', 'sourceComponent']
const extra = (o: Fields, keys: string[]) => Object.keys(o).some((k) => !keys.includes(k))
const validKey = (key: unknown): key is string =>
  typeof key === 'string' && !!key && key === key.trim() && !/[\u0000-\u001f]/.test(key)
const keyAt = (step: TemplateStep, i: number) => step.key || 'step-' + (i + 1)
const aliases: Record<string, Record<string, string>> = {
  script: { script: 'scriptContent', executeUser: 'execUser', hostInfos: 'hosts' },
  sendFile: { sourcePath: 'filePath', path: 'targetPath', hostInfos: 'hosts' },
  sleepStep: { sleepSecond: 'seconds' },
}

function someText(value: unknown, check: (s: string) => boolean, depth = 0): boolean {
  if (depth > 24) return true
  if (typeof value === 'string') return check(value)
  return (
    !!value &&
    typeof value === 'object' &&
    Object.entries(value).some(([key, v]) => check(key) || someText(v, check, depth + 1))
  )
}
const unsafe = (value: unknown) =>
  someText(
    value,
    (s) =>
      secret(s) ||
      sensitiveKey(s) ||
      /(?:password|passwd|secret|token|authorization|credential|pwd)\s*[:=]|\*{6,}|\[redacted\]/i.test(
        s,
      ),
  )

function policyOf(value: unknown, timeout?: unknown) {
  const policy = value === undefined ? {} : value
  if (!object(policy)) return
  for (const [key, v] of Object.entries(policy)) {
    if (key === 'onFailure' && (v === 'continue' || v === 'fail')) continue
    if (key === 'cancelOthersOnFailure' && typeof v === 'boolean') continue
    if (
      ![
        'retryCount',
        'retryIntervalSeconds',
        'startAfterSeconds',
        'timeoutSeconds',
        'batchSize',
        'maxConcurrency',
        'failureTolerancePercent',
      ].includes(key) ||
      typeof v !== 'number' ||
      !Number.isSafeInteger(v) ||
      v < 0 ||
      (key === 'timeoutSeconds' && (!v || v > 604800)) ||
      (key === 'failureTolerancePercent' && v > 100)
    )
      return
  }
  if (timeout === undefined) return { ...policy }
  if (
    !['number', 'string'].includes(typeof timeout) ||
    !/^[1-9]\d*$/.test(String(timeout)) ||
    Number(timeout) > 604800 ||
    (policy.timeoutSeconds !== undefined && policy.timeoutSeconds !== Number(timeout))
  )
    return
  return { ...policy, timeoutSeconds: Number(timeout) }
}

function origin(value: unknown): value is NonNullable<TemplateStep['sourceComponent']> {
  return (
    object(value) &&
    !extra(value, ['id', 'code', 'name', 'revision']) &&
    validKey(value.id) &&
    validKey(value.name) &&
    (value.code === undefined || validKey(value.code)) &&
    typeof value.revision === 'number' &&
    Number.isSafeInteger(value.revision) &&
    value.revision > 0
  )
}

export function common(step: TemplateStep) {
  return step.type?.trim().toLowerCase() === 'common'
}

function validDeps(deps: unknown, seen: Set<string>): deps is string[] {
  return Array.isArray(deps) && new Set(deps).size === deps.length && deps.every((k) => seen.has(k))
}

// 生成键之前固定原本由服务端按序号分配的隐式键，避免展开改变后面步骤的身份。
export function invalidGraph(steps: TemplateStep[]) {
  const seen = new Set<string>()
  for (const [i, step] of steps.entries()) {
    const key = keyAt(step, i)
    if (!validKey(key) || seen.has(key) || !validDeps(step.dependsOn ?? [], seen)) return true
    seen.add(key)
  }
  return false
}

export interface PreviewRow {
  name: string
  type: string
  issues: string[]
  step?: TemplateStep
  warning?: string
  fields?: string[]
  originalKey?: string
  originalDeps?: string[]
}

function prepare(
  parsed: Parsed,
  registry: StepTypeDescriptor[],
  params: TemplateParam[],
): PreviewRow {
  const src = parsed.value
  const row: PreviewRow = { name: '', type: '', issues: [] }
  const reject = (reason: string) => ({ ...row, issues: [reason] })
  if (!src) return reject(parsed.error ?? L.invalid)
  const type = text(src.stepType)
  const name = text(src.stepName)
  if (name.trim() && !unsafe(name)) row.name = name
  const descriptor = registry.find((d) => d.type === type)
  if (/^[a-zA-Z][a-zA-Z0-9_-]{0,63}$/.test(type)) row.type = descriptor?.displayName || type
  if (
    !name.trim() ||
    !type ||
    ['config', 'name', 'type', 'disabled'].some((k) => Object.hasOwn(src, k))
  )
    return reject(L.format)
  if (unsafe(src)) return reject(L.unsafe)
  if (validKey(src.key)) row.originalKey = src.key
  if (Array.isArray(src.dependsOn) && src.dependsOn.every(validKey))
    row.originalDeps = src.dependsOn
  if (
    type === 'sleepStep' &&
    ['startAmId', 'startName', 'amName', 'skip', 'dependMapping'].some((k) => k in src)
  )
    return reject(L.wait)
  if (type === 'updateConfig' || type === 'sendAPI') return reject(L.special)
  const fields = declaredFields(descriptor)
  if (!descriptor || !fields || descriptor.deprecated || type === 'common')
    return reject(L.unsupported)
  if (descriptor.available === false) row.warning = descriptor.unavailableReason || L.notReady
  if ('key' in src && !validKey(src.key)) return reject(L.key)
  if ('dependsOn' in src && (!Array.isArray(src.dependsOn) || !src.dependsOn.every(validKey)))
    return reject(L.dependency)
  const policy = policyOf(src.policy, src.timeOut)
  if (!policy || ('disable' in src && typeof src.disable !== 'boolean')) return reject(L.policy)
  const cfg: Fields = {}
  const step: TemplateStep = {
    key: text(src.key),
    name,
    type,
    config: cfg,
    disable: src.disable === true,
    policy,
    dependsOn: Array.isArray(src.dependsOn) ? [...src.dependsOn] : [],
  }
  if ('sourceComponent' in src) {
    if (!origin(src.sourceComponent)) return reject(L.extensions)
    step.sourceComponent = src.sourceComponent
  }
  const issues = new Set<string>()
  for (const [field, v] of Object.entries(src)) {
    if (['stepType', 'stepName', 'timeOut', ...standard].includes(field)) continue
    if (
      metadata.includes(field) ||
      (field === 'hostInfos' &&
        v === placeholder &&
        ['startStep', 'sleepStep', 'sqlTool'].includes(type))
    ) {
      Object.assign(step, { [field]: v })
      continue
    }
    const k = aliases[type]?.[field] ?? field
    if (Object.hasOwn(cfg, k)) {
      issues.add(L.duplicate)
      continue
    }
    const def = fields.find((f) => f.key === k)
    if (!def) {
      issues.add(L.extensions)
      continue
    }
    const valid =
      def.type === 'integer'
        ? Number.isSafeInteger(v)
        : def.type === 'string'
          ? typeof v === 'string'
          : def.type === 'boolean'
            ? typeof v === 'boolean'
            : def.type === 'stringMap'
              ? object(v) && Object.values(v).every((x) => typeof x === 'string')
              : def.type === 'hosts'
                ? (!!text(v).trim() && v !== placeholder) ||
                  (Array.isArray(v) && v.length && v.every(validKey))
                : def.type === 'replacements' &&
                  Array.isArray(v) &&
                  v.every(
                    (x) =>
                      object(x) &&
                      !extra(x, ['key', 'value']) &&
                      typeof x.key === 'string' &&
                      typeof x.value === 'string',
                  )
    if (!valid) issues.add(L.field + ' · ' + k)
    cfg[k] = v
  }
  for (const field of fields) {
    if (
      (field.required || field.requiredFor?.some((k) => cfg[k])) &&
      (!Object.hasOwn(cfg, field.key) || cfg[field.key] === '')
    ) {
      issues.add(L.field + ' · ' + field.key)
    }
  }
  const sources = fields.filter((f) => f.choice === 'source')
  if (sources.length && sources.filter((f) => text(cfg[f.key]).trim()).length !== 1)
    issues.add(L.source)
  if (type === 'sleepStep') {
    const seconds = Number(cfg.seconds ?? 0),
      millis = Number(cfg.millis ?? 0)
    if (
      !('seconds' in cfg || 'millis' in cfg) ||
      seconds < 0 ||
      millis < 0 ||
      seconds * 1000 + millis > 86400000
    )
      issues.add(L.field)
  }
  if (hasUnknownReference(step, params)) issues.add(L.reference)
  return { ...row, fields: Object.keys(cfg), issues: [...issues], step }
}

// 不按名称猜输出作用域。确认后还可能修改参数，因此保存副本前再做一次依赖核对。
function hasUnknownReference(step: TemplateStep, params: TemplateParam[]) {
  return Object.entries(step.config ?? {}).some(([k, v]) =>
    someText(v, (s) => {
      if (!s.includes('${')) return false
      const stripped = s.replace(/\$\{([\w.-]+)(?:\[\d+(?:,\d+)*\])?\}/g, (token, key) =>
        params.some((p) => p.key === key && !p.sensitive && (k !== 'hosts' || p.type === 'host'))
          ? ''
          : token,
      )
      return stripped.includes('${')
    }),
  )
}

export function copyIssue(
  steps: TemplateStep[],
  registry: StepTypeDescriptor[] | undefined,
  params: TemplateParam[],
) {
  if (invalidGraph(steps)) return L.dependency
  for (const step of steps) {
    if (!registry || !declaredFields(registry.find((d) => d.type === step.type))) return L.notReady
    if (
      extra({ ...step }, ['type', 'name', 'config', ...standard, ...metadata, 'hostInfos']) ||
      (step.sourceComponent && !origin(step.sourceComponent)) ||
      !policyOf(step.policy)
    )
      return L.extensions
    if (
      step.type !== 'sendAPI' &&
      step.type !== 'updateConfig' &&
      hasUnknownReference(step, params)
    )
      return L.missingReference
  }
}

export function previewCommon(
  steps: TemplateStep[],
  index: number,
  registry: StepTypeDescriptor[] | undefined,
  params: TemplateParam[],
) {
  const parent = steps[index]
  const parsed = readCommon(parent?.config?.yamlString)
  const rows = parsed.items.map((item) => prepare(item, registry ?? [], params))
  const problems = new Set<string>()
  if (parsed.problem) problems.add(parsed.problem)
  if (!registry) problems.add(L.notReady)
  if (
    !parent ||
    parent.type !== 'common' ||
    parent.sourceComponent ||
    extra({ ...parent }, ['name', 'type', 'config', ...standard]) ||
    !object(parent.config) ||
    extra(parent.config, ['yamlString', 'hostInfos']) ||
    ('hostInfos' in parent.config && parent.config.hostInfos !== placeholder)
  )
    problems.add(L.extensions)
  if (invalidGraph(steps)) problems.add(L.dependency)
  if (steps.length - 1 + rows.length > 1000) problems.add(L.total)
  if (
    parent?.disable ||
    !policyOf(parent?.policy) ||
    Object.entries(parent?.policy ?? {}).some(
      ([k, v]) => !(k === 'onFailure' && v === 'fail') && !(k === 'retryCount' && v === 0),
    )
  )
    problems.add(L.policy)

  const original = steps.map((s, i) => (s.key ? s : { ...s, key: keyAt(s, i) }))
  const group = original[index]
  const taken = new Set(original.map((s) => s.key))
  const children = new Set<string>()
  const startNames = new Set(original.filter((s) => s.type === 'startStep').map((s) => s.name))
  const edges = new Map<string, string[]>()
  const before = new Set(original.slice(0, index).map((s) => s.key))
  let last = ''
  for (const [i, row] of rows.entries()) {
    const child = row.step
    if (!child || !group) continue
    const final = i === rows.length - 1
    if (!child.key) child.key = final ? group.key : group.key + '-' + (i + 1)
    if ((taken.has(child.key) && !(final && child.key === group.key)) || children.has(child.key))
      row.issues.push(L.key)
    if (child.type === 'startStep') {
      if (startNames.has(child.name)) row.issues.push(L.startConflict)
      startNames.add(child.name)
    }
    const deps = child.dependsOn ?? []
    if (i === 0) {
      if (!validDeps(deps, before)) row.issues.push(L.dependency)
      child.dependsOn = [...new Set([...(group.dependsOn ?? []), ...deps])]
      if (
        !group.dependsOn?.length &&
        deps.length &&
        index &&
        !deps.includes(original[index - 1].key)
      )
        row.issues.push(L.dependency)
    } else if (!validDeps(deps, children)) row.issues.push(L.dependency)
    edges.set(child.key, deps.length ? deps : last ? [last] : [])
    children.add(child.key)
    last = child.key
  }
  const reached = new Set<string>()
  function visit(key: string) {
    if (reached.has(key)) return
    reached.add(key)
    for (const dep of edges.get(key) ?? []) visit(dep)
  }
  if (rows.every((row) => row.step && !row.issues.length)) {
    visit(last)
    for (const row of rows) if (row.step && !reached.has(row.step.key)) row.issues.push(L.branch)
  }

  const after = original.slice(index + 1)
  const changed = last && group && group.key !== last
  const affected = changed
    ? after.filter((step) => step.dependsOn?.includes(group.key)).map((step) => step.name)
    : []
  if (
    group &&
    original.some(
      (s, i) =>
        i !== index &&
        someText(s.config, (v) => v.includes('${' + group.key) || v.includes('${' + group.name)),
    )
  )
    problems.add(L.reference)
  const next = [
    ...original.slice(0, index),
    ...rows.flatMap((r) => r.step ?? []),
    ...after.map((step) =>
      changed && step.dependsOn?.includes(group.key)
        ? { ...step, dependsOn: step.dependsOn.map((k) => (k === group.key ? last : k)) }
        : step,
    ),
  ]
  if (rows.every((row) => row.step && !row.issues.length) && !next.some(common)) {
    const issue = copyIssue(next, registry, params)
    if (issue) problems.add(issue)
  }
  return {
    rows,
    problems: [...problems],
    affected,
    last,
    next: problems.size || rows.some((r) => r.issues.length) ? undefined : next,
  }
}
