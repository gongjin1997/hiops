import { editableType } from '../../stepInputs'
import { hostAction } from '../../hostOperations/declarations'
import type { TemplateParam, TemplateStep } from '../../api'
import V from '../messages.json'
import L from './messages.json'

type ObjectMap = Record<string, unknown>
const object = (value: unknown): value is ObjectMap =>
  !!value && typeof value === 'object' && !Array.isArray(value)

const stepKeys = new Set([
  'key',
  'name',
  'type',
  'dependsOn',
  'config',
  'policy',
  'disable',
  'sourceComponent',
])

const paramKeys = new Set([
  'key',
  'type',
  'label',
  'description',
  'defaultValue',
  'required',
  'sensitive',
])
const templateKeys = new Set([
  'id',
  'revision',
  'name',
  'version',
  'description',
  'readOnly',
  'sourceVersionId',
  'parameters',
  'steps',
  'createdBy',
  'updatedAt',
])

function param(item: unknown): TemplateParam {
  if (!object(item) || Object.keys(item).some((k) => !paramKeys.has(k)))
    throw new Error(L.invalidParams)
  const { key, type, label, description, required, sensitive, defaultValue } = item
  if (
    typeof key !== 'string' ||
    !key.trim() ||
    (type !== 'string' && type !== 'host' && type !== 'bool') ||
    (label !== undefined && typeof label !== 'string') ||
    (description !== undefined && typeof description !== 'string') ||
    (required !== undefined && typeof required !== 'boolean') ||
    (sensitive !== undefined && typeof sensitive !== 'boolean') ||
    (defaultValue != null &&
      typeof defaultValue !== 'string' &&
      !(type === 'bool' && typeof defaultValue === 'boolean'))
  )
    throw new Error(L.invalidParams)
  return {
    key: key.trim(),
    type,
    label,
    description,
    required,
    sensitive,
    defaultValue: defaultValue == null ? undefined : String(defaultValue),
  }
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
  if (!object(data) || data.formatVersion !== 2 || Object.keys(data).length !== 2)
    throw new Error(L.invalid)
  const tpl = data.template
  if (
    !object(tpl) ||
    Object.keys(tpl).some((k) => !templateKeys.has(k)) ||
    !Array.isArray(tpl.steps) ||
    !tpl.steps.length
  )
    throw new Error(L.invalid)
  const parameters = tpl.parameters ?? []
  if (!Array.isArray(parameters)) throw new Error(L.invalidParams)
  const steps = tpl.steps
  for (const step of steps) {
    if (!object(step)) throw new Error(L.invalid)
    const type = step.type
    if (
      typeof type !== 'string' ||
      !type.trim() ||
      Object.keys(step).some((k) => !stepKeys.has(k)) ||
      (step.config !== undefined && !object(step.config))
    )
      throw new Error(L.invalid)
    if (
      hostAction(type) &&
      object(step.config) &&
      ('password' in step.config || 'passwordSet' in step.config || 'passwordRef' in step.config)
    )
      throw new Error(L.invalid)
    if (!editableType(type)) throw new Error(V.unsupported)
  }
  const description = tpl.description ?? ''
  const version = tpl.version ?? ''
  if (typeof description !== 'string' || typeof version !== 'string') throw new Error(L.invalid)
  // 文件中的编号、修订、名称、归属及读写标记均不能作为目标凭据。
  const content: Imported = { version, steps, parameters: parameters.map(param), description }
  return { name: tpl.name, content }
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
    [L.invalidParams, L.unsafe, V.unsupported].includes(error.message)
    ? error.message
    : fallback
}
