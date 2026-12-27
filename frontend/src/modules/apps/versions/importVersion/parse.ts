import { editableType } from '../../stepInputs'
import { hostAction } from '../../hostOperations/declarations'
import type { TemplateParam, TemplateStep } from '../../api'
import V from '../messages.json'
import L from './messages.json'

type ObjectMap = Record<string, unknown>
const object = (value: unknown): value is ObjectMap =>
  !!value && typeof value === 'object' && !Array.isArray(value)

function param(item: unknown, legacy: boolean): TemplateParam {
  if (!object(item)) throw new Error(L.invalidParams)
  function field(...names: string[]) {
    const values = names.map((k) => (item as ObjectMap)[k]).filter((v) => v != null)
    if (values.some((v) => v !== values[0])) throw new Error(L.legacy)
    return values[0]
  }
  const key = legacy ? field('key', 'varName', 'name') : item.key
  const rawType = legacy ? field('varType', 'type') : item.type
  const desc = legacy ? field('description', 'desc') : item.description
  const def = legacy
    ? field('defaultValue', 'defaultVal', 'value')
    : field('defaultValue', 'defaultBool')
  if (
    typeof key !== 'string' ||
    !key.trim() ||
    (rawType != null && typeof rawType !== 'string') ||
    (desc != null && typeof desc !== 'string') ||
    (item.label != null && typeof item.label !== 'string') ||
    (item.required != null && typeof item.required !== 'boolean') ||
    (item.sensitive != null && typeof item.sensitive !== 'boolean')
  )
    throw new Error(L.invalidParams)
  const input = rawType?.trim().toLowerCase() || 'string'
  const type = input === 'hosts' ? 'host' : input === 'boolean' ? 'bool' : input
  if (
    !['string', 'host', 'bool'].includes(type) ||
    (def != null && typeof def !== 'string' && !(type === 'bool' && typeof def === 'boolean'))
  )
    throw new Error(L.invalidParams)
  return {
    key: key.trim(),
    type,
    label: item.label ?? undefined,
    required: item.required ?? undefined,
    sensitive: item.sensitive ?? undefined,
    description: desc ?? undefined,
    defaultValue: def == null ? undefined : String(def),
  }
}

function parameters(tpl: ObjectMap) {
  if (tpl.parameters != null) {
    if (!Array.isArray(tpl.parameters)) throw new Error(L.invalidParams)
    if (
      [tpl.stepParams, tpl.declaredVars].some((v) => v != null && (!Array.isArray(v) || v.length))
    )
      throw new Error(L.legacy)
    return tpl.parameters.map((p) => param(p, false))
  }
  const result = new Map<string, TemplateParam>()
  for (const group of [tpl.stepParams, tpl.declaredVars]) {
    if (group == null) continue
    if (!Array.isArray(group)) throw new Error(L.legacy)
    for (const row of group) {
      const p = param(row, true)
      // 两种旧格式可能同时给出同名参数。存在歧义时拒绝导入，避免覆盖默认值。
      if (result.has(p.key)) throw new Error(L.legacy)
      result.set(p.key, p)
    }
  }
  return [...result.values()]
}

export type Imported = {
  version: string
  steps: TemplateStep[]
  parameters: TemplateParam[]
  description: string
}

function readTemplate(text: string) {
  let data: unknown
  // JSON 数字进入浏览器后可能已被舍入。整个文件检查通过后才允许预览和提交。
  let unsafe = false
  try {
    data = JSON.parse(text.replace(/^\uFEFF/, ''), (_, value: unknown) => {
      if (
        typeof value === 'number' &&
        (!Number.isFinite(value) || (Number.isInteger(value) && !Number.isSafeInteger(value)))
      ) {
        unsafe = true
      }
      return value
    })
  } catch {
    throw new Error(L.invalid)
  }
  if (unsafe) throw new Error(L.unsafe)
  if (!object(data) || (data.formatVersion != null && data.formatVersion !== 2))
    throw new Error(L.invalid)
  const tpl = Object.hasOwn(data, 'template') ? data.template : data
  if (!object(tpl) || !Array.isArray(tpl.steps) || !tpl.steps.length) throw new Error(L.invalid)
  const steps = tpl.steps
  for (const step of steps) {
    if (!object(step) || 'legacyCustom' in step) throw new Error(L.invalid)
    const type = step.stepType ?? step.type
    if (
      typeof type !== 'string' ||
      !type.trim() ||
      ('stepType' in step && ('config' in step || 'type' in step || 'name' in step)) ||
      (step.config != null && !object(step.config))
    )
      throw new Error(L.invalid)
    if (
      hostAction(type.trim()) &&
      [step, step.config].some((v) => object(v) && ('password' in v || 'passwordSet' in v))
    )
      throw new Error(L.invalid)
    if (!editableType(type)) throw new Error(V.unsupported)
  }
  const description = tpl.description ?? tpl.descInfo ?? ''
  const version = tpl.version ?? tpl.amVersion ?? ''
  if (typeof description !== 'string' || typeof version !== 'string') throw new Error(L.invalid)
  // 文件中的编号、修订、名称、归属及读写标记均不能作为目标凭据。
  const content: Imported = { version, steps, parameters: parameters(tpl), description }
  return { name: tpl.name ?? tpl.amName, content }
}

export function parseTemplate(text: string) {
  return readTemplate(text).content
}

export function parseNewTemplate(text: string) {
  const { name, content } = readTemplate(text)
  if (typeof name !== 'string' || !name.trim()) throw new Error(L.invalid)
  return { ...content, name: name.trim() }
}

export function importError(error: unknown, fallback = L.invalid) {
  return error instanceof Error &&
    [L.legacy, L.invalidParams, L.unsafe, V.unsupported].includes(error.message)
    ? error.message
    : fallback
}
