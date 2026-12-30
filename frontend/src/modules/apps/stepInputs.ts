import type { ScriptRecord, StepInputField, TemplateParam } from '@/api/schema'
import { scriptRules } from '@/domain/Scripts/binding'
import type { TemplateStep } from './api'
import type { FieldError } from '@/lib/request/errors'
import { writeId } from './hostOperations/accounts'
import M from './stepMessages.json'
import { differing, untouched } from './issues'

export type Config = Record<string, unknown>
export type Issue = { path: string; message: string }
export const text = (value: unknown) => (typeof value === 'string' ? value : '')

export const repositoryId = 'repositoryFileId'
export const repositoryDigest = 'repositoryFileSha256'
export const fileSource = [repositoryId, repositoryDigest]
export const scriptSource = [
  'scriptId',
  'scriptContent',
  'scriptType',
  'scriptDigest',
  'scriptName',
]
export const sqlSource = ['sqlFile', 'sqlContent'] as const

export const UPDATE = 'updateConfig'

export function publishedParameters(step: { type: string; config?: Config; disable?: boolean }) {
  const rows = step.config?.configs
  if (step.type !== UPDATE || step.disable || !Array.isArray(rows)) return []
  return rows.flatMap((row): string[] =>
    typeof row?.parameter === 'string' && row.parameter ? [row.parameter] : [],
  )
}

/** 只有声明一次的普通参数才可引用。 */
export function referenceParams(params: TemplateParam[]) {
  const counts = new Map<string, number>()
  for (const { key } of params) counts.set(key, (counts.get(key) ?? 0) + 1)
  return params.filter(
    (p) => !p.sensitive && p.key && !/[{}$]/.test(p.key) && counts.get(p.key) === 1,
  )
}

export function templateSources(definitions: TemplateParam[], type?: TemplateParam['type']) {
  return referenceParams(definitions)
    .filter((p) => (!type || p.type === type) && /^[A-Za-z_][A-Za-z0-9_.-]{0,127}$/.test(p.key))
    .map((p) => ({ value: '${' + p.key + '}', label: p.label ? `${p.label} (${p.key})` : p.key }))
}

export function scalarParams(params: TemplateParam[]) {
  return referenceParams(params).filter((p) => p.type !== 'host')
}

/** 平台自己执行的步骤和主机操作只执行一次，不能自动重试或容忍部分失败。 */
export const invalidPolicy = ({ policy }: TemplateStep) =>
  !!policy?.retryCount || !!policy?.failureTolerancePercent || policy?.onFailure === 'continue'

export const stepLabel = (key: string) => (Object.hasOwn(M, key) ? M[key as keyof typeof M] : key)
export function required(field: StepInputField, config: Config) {
  return field.required || field.requiredFor?.some((key) => !!config[key])
}

/** 错误路径对应的输入框。文件的编号和摘要共用一个来源框。 */
export function fieldPath(path: string) {
  const name = path.replace(/^config\./, '')
  return fileSource.includes(name) ? 'file-source' : name
}

export function fieldError(issues: Issue[], ...keys: string[]) {
  return issues
    .filter((issue) => keys.includes(fieldPath(issue.path)))
    .map((issue) => issue.message)
    .join(' ')
}

export function changed(config: Config, key: string, value: unknown) {
  const next = { ...config }
  if (value == null || value === '') delete next[key]
  else next[key] = value
  return next
}

/** 换脚本来源：清掉另一种来源的内容。换成已登记脚本时，登记里还有的参数沿用原值。 */
export function scriptConfig(config: Config, inline: boolean, script?: ScriptRecord) {
  const next = { ...config }
  for (const k of scriptSource) delete next[k]
  if (inline) return { ...next, scriptType: 'shell', scriptContent: '' }
  if (!script) return next
  const rules = scriptRules(script.paramRules)
  const params = Object.entries(config.params ?? {}).filter(([key]) => Object.hasOwn(rules, key))
  return {
    ...next,
    scriptId: script.id,
    scriptDigest: script.sha256,
    params: Object.fromEntries(params),
    ...(script.executeUser && { execUser: script.executeUser }),
  }
}

export function replaceSql(config: Config, key: (typeof sqlSource)[number], value: string) {
  const next = { ...config }
  for (const k of [...sqlSource, 'sqlVersion', 'forceExecute']) delete next[k]
  if (key !== 'sqlContent') next.forceExecute = false
  next[key] = value
  return next
}

// 这些字段一起决定一件事，改其中一个，另外几个的错误也不再成立。
const groups: [RegExp, string][] = [
  [new RegExp(`^config\\.(${scriptSource.join('|')})$`), 'config.script-source'],
  [new RegExp(`^config\\.(${sqlSource.join('|')})$`), 'config.sql-source'],
  [new RegExp(`^config\\.(${fileSource.join('|')})$`), 'config.file-source'],
  [/^config\.(ruleId|authType|apiUrl)$/, 'config.api-rule'],
  [/^(config\.fileParams\[\d+\])\.(mode|owner)$/, '$1.access'],
  [/^(config\.configs\[\d+\])\.(itemId|key)$/, '$1.itemId'],
]
const grouped = (path: string) =>
  groups.reduce((value, [pattern, group]) => value.replace(pattern, group), path)

/** 步骤改动后还成立的错误。步骤移动位置后，错误跟着它走；删掉或换了类型就不再保留。 */
export function remainingIssues(errors: FieldError[], old: TemplateStep[], next: TemplateStep[]) {
  return errors.flatMap((issue) => {
    const match = /^steps\[(\d+)\]\.(.+)$/.exec(issue.field)
    const step = match && old[Number(match[1])]
    if (!step) return []
    const moved = next.indexOf(step)
    if (moved >= 0) return [{ ...issue, field: `steps[${moved}].${match[2]}` }]
    const edited = next[Number(match[1])]
    if (!edited || step.type !== edited.type || step.key !== edited.key) return []
    const paths = differing(step, edited)
    // 输入的新口令不在配置里，单独比较。
    if (writeId(step.config) !== writeId(edited.config)) paths.push('config.password')
    const path = { ...issue, field: grouped(match[2]) }
    return untouched([path], paths.map(grouped)).length ? [issue] : []
  })
}
