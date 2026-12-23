import type { TemplateParam, TemplateStep } from '../api'
import { ApiError, isApiError, type FieldError } from '@/lib/request/errors'
import { invalidPolicy, scalarParams } from '../configUpdates'
import {
  SEND,
  bytes,
  control,
  managedHeader,
  matchRule,
  protectedUrl,
  secret,
  sensitiveKey,
  type Rule,
} from './rules'
import L from './messages.json'
import { jsonProblem } from './rawJson/check'
import J from './rawJson/messages.json'

export type Pair = { key: string; value: string }
export type BodyRow = {
  key: string
  type: 'string' | 'number' | 'boolean' | 'ref'
  value: string | number | boolean | null
}
export type RequestData = {
  execMachine?: 'local'
  apiUrl: string
  apiType: string
  ruleId?: string
  authType?: string
  header?: Pair[]
  receiveParams?: Pair[]
  bodyFormat?: 'json' | 'form' | 'none'
  bodyFields?: BodyRow[]
  body?: string
  timeoutSeconds?: number
  successCode?: string
  successTexts?: string[]
}
export const methods = ['GET', 'POST', 'PUT', 'DELETE']
export const bodyTypes = { string: L.text, number: L.number, boolean: L.boolean, ref: L.ref }
export const initialRequest = (): RequestData => ({
  execMachine: 'local',
  apiType: 'GET',
  apiUrl: '',
  bodyFormat: 'none',
})
export const bodyFormat = (data: RequestData) =>
  data.bodyFormat || (data.bodyFields?.length ? 'json' : 'none')
const text = (v: unknown) => typeof v === 'string'
const known = [
  'execMachine',
  'apiUrl',
  'apiType',
  'ruleId',
  'authType',
  'header',
  'receiveParams',
  'bodyFormat',
  'bodyFields',
  'body',
  'timeoutSeconds',
  'successCode',
  'successTexts',
]
const pairs = (rows: unknown) =>
  rows === undefined ||
  (Array.isArray(rows) &&
    rows.every(
      (r) =>
        r &&
        text(r.key) &&
        text(r.value) &&
        Object.keys(r).every((k) => k === 'key' || k === 'value'),
    ))

// 不把旧版隐藏、混合格式或迁移中的请求转换成新请求。原样保留步骤和来源。
export function requestData(step: TemplateStep, component = false): RequestData | undefined {
  const v = step.config
  if (
    !v ||
    !Object.keys(v).every((k) => known.includes(k)) ||
    (v.body !== undefined && !text(v.body)) ||
    !text(v.apiUrl) ||
    !text(v.apiType) ||
    !methods.includes(v.apiType) ||
    ![undefined, '', 'local'].includes(v.execMachine as string) ||
    ![undefined, '', 'json', 'form', 'none'].includes(v.bodyFormat as string) ||
    ['authType', 'ruleId', 'successCode'].some((k) => v[k] !== undefined && !text(v[k])) ||
    (v.timeoutSeconds !== undefined && !Number.isFinite(v.timeoutSeconds)) ||
    !pairs(v.header) ||
    !pairs(v.receiveParams) ||
    (v.successTexts !== undefined &&
      (!Array.isArray(v.successTexts) || !v.successTexts.every(text)))
  )
    return
  if (
    v.body &&
    (component ||
      v.apiType === 'GET' ||
      v.bodyFormat !== 'json' ||
      v.bodyFields !== undefined ||
      jsonProblem(v.body))
  )
    return
  if (
    v.bodyFields !== undefined &&
    (!Array.isArray(v.bodyFields) ||
      !v.bodyFields.every(
        (r) =>
          r &&
          text(r.key) &&
          Object.hasOwn(bodyTypes, r.type) &&
          Object.keys(r).every((k) => ['key', 'value', 'type'].includes(k)) &&
          (r.type === 'number'
            ? r.value === null || Number.isFinite(r.value)
            : r.type === 'boolean'
              ? typeof r.value === 'boolean'
              : text(r.value)),
      ))
  )
    return
  return v as RequestData
}

const variable = /^[a-zA-Z_][a-zA-Z0-9_.-]{0,127}$/
export const refOf = (key: string) => '${' + key + '}'
export function references(params: TemplateParam[], aliases: Pair[] = []) {
  const names = new Map<string, string>()
  for (const p of scalarParams(params))
    if (variable.test(p.key) && !sensitiveKey(p.key)) names.set(p.key, p.label || p.key)
  for (const a of aliases) if (variable.test(a.key) && !sensitiveKey(a.key)) names.set(a.key, a.key)
  return Array.from(names, ([key, label]) => ({ label, value: refOf(key) }))
}
export function usesSensitive(data: RequestData) {
  return (
    (!!data.body && jsonProblem(data.body) === L.protected) ||
    protectedUrl(data.apiUrl) ||
    secret(data.successCode ?? '') ||
    data.successTexts?.some(secret) ||
    [...(data.receiveParams ?? []), ...(data.header ?? []), ...(data.bodyFields ?? [])].some(
      (r) =>
        sensitiveKey(r.key) || secret(r.key) || (typeof r.value === 'string' && secret(r.value)),
    )
  )
}
export function protectedRequest(step: TemplateStep, component = false) {
  const data = requestData(step, component)
  if (!data) return step.config?.authMigrationStatus ? L.migrate : L.legacy
  return usesSensitive(data) ? L.legacy : undefined
}

export function validateRequest(
  step: TemplateStep,
  index: number,
  data: RequestData,
  rules: Rule[],
  params: TemplateParam[],
  component: boolean,
) {
  const out: FieldError[] = []
  const add = (key: string, message: string) => {
    out.push({ field: 'steps[' + index + '].config.' + key, message })
  }
  const knownRefs = new Set(references(params).map((p) => p.value))
  const refValid = (ref: string) =>
    !sensitiveKey(ref.slice(2, -1)) && (component || knownRefs.has(ref))
  const validRefs = (v: string) => {
    const tail = v.replace(/\$\{[a-zA-Z_][a-zA-Z0-9_.-]{0,127}\}/g, (ref) =>
      refValid(ref) ? '' : '${',
    )
    return !tail.includes('${')
  }
  if (invalidPolicy(step)) add('execMachine', L.invalidPolicy)
  if (usesSensitive(data)) {
    add('execMachine', L.protected)
    return out
  }
  const { rule, error } = matchRule(rules, data.apiUrl)
  if (!rule) add('apiUrl', error)
  else if (
    (data.ruleId && data.ruleId !== rule.id) ||
    (data.authType && data.authType !== rule.authType)
  )
    add('ruleId', L.changed)
  const format = bodyFormat(data)
  if (!methods.includes(data.apiType)) add('apiType', L.badMethod)
  if (
    (data.apiType === 'GET' && format !== 'none') ||
    (format === 'none' && data.bodyFields?.length)
  )
    add('bodyFormat', L.badFormat)
  if (data.body) {
    const issue =
      component || data.apiType === 'GET' || format !== 'json' || data.bodyFields !== undefined
        ? J.mixed
        : jsonProblem(data.body)
    if (issue) add('body', issue)
  }
  for (const name of ['receiveParams', 'header', 'bodyFields'] as const) {
    const rows = data[name] ?? []
    if (rows.length > (name === 'bodyFields' ? 128 : 64)) add(name, L.limit)
    const seen = new Set<string>()
    rows.forEach((row, i) => {
      const prefix = name + '[' + i + '].'
      const key = row.key.trim()
      const header = name === 'header'
      const id = header ? key.toLowerCase() : key
      if (
        !key ||
        control(row.key) ||
        bytes(key) > (header ? 256 : 128) ||
        key.includes('${') ||
        (header && !/^[!#$%&'*+.^_`|~\w-]+$/.test(key)) ||
        (name === 'receiveParams' && !variable.test(key))
      )
        add(prefix + 'key', L.badKey)
      else if (header && managedHeader(key)) add(prefix + 'key', L.forbidden)
      else if (seen.has(id)) add(prefix + 'key', L.duplicate)
      seen.add(id)
      if ('type' in row) {
        const value = row.value
        if (
          row.type === 'number' &&
          (typeof value !== 'number' ||
            !Number.isFinite(value) ||
            Math.abs(value) > Number.MAX_SAFE_INTEGER)
        )
          add(prefix + 'value', L.badNum)
        if (
          row.type === 'ref' &&
          !(
            (typeof value === 'string' && knownRefs.has(value)) ||
            (component &&
              typeof value === 'string' &&
              /^\$\{[a-zA-Z_][a-zA-Z0-9_.-]{0,127}\}$/.test(value) &&
              refValid(value))
          )
        )
          add(prefix + 'value', L.reference)
        if (row.type === 'string' && typeof value === 'string' && value.includes('${'))
          add(prefix + 'value', L.reference)
      } else {
        const value = row.value
        if (bytes(value) > 4096 || (header && control(value))) add(prefix + 'value', L.badValue)
        if (!validRefs(value)) add(prefix + 'value', L.reference)
        if (name === 'receiveParams') knownRefs.add(refOf(key))
        if (header && id === 'content-type') {
          const media = value.split(';')[0].trim().toLowerCase()
          if (
            (format === 'json' && media !== 'application/json' && !media.endsWith('+json')) ||
            (format === 'form' && media !== 'application/x-www-form-urlencoded')
          )
            add(prefix + 'value', L.contentType)
        }
      }
    })
    if (name === 'receiveParams' && !validRefs(data.apiUrl)) add('apiUrl', L.reference)
  }
  const rows = data.bodyFields ?? []
  const size =
    format === 'form'
      ? new URLSearchParams(rows.map((r) => [r.key, String(r.value)])).toString()
      : JSON.stringify(Object.fromEntries(rows.map((r) => [r.key, r.value])))
  if (bytes(size) > 65536) add('bodyFields', L.tooLong)
  const timeout = data.timeoutSeconds
  if (
    timeout !== undefined &&
    (!Number.isInteger(timeout) ||
      timeout < 1 ||
      timeout > Math.min(300, step.policy?.timeoutSeconds || 300))
  )
    add('timeoutSeconds', L.badTimeout)
  if (data.successCode && !/^[1-5]\d{2}$/.test(data.successCode)) add('successCode', L.badCode)
  const texts = data.successTexts ?? []
  if (texts.length > 16) add('successTexts', L.limit)
  texts.forEach((v, i) => {
    if (!v.trim() || bytes(v) > 256 || control(v) || v.includes('${') || texts.indexOf(v) !== i)
      add('successTexts[' + i + ']', L.noText)
  })
  return out
}

// 错误只带协议允许的定位路径和本地提示，避免把原地址、请求数据或未知键放进消息和步骤卡。
export function apiSaveError(err: unknown, steps: TemplateStep[]) {
  if (!isApiError(err) || !steps.some((st) => st.type === SEND)) return err
  const fields = err.fieldErrors.map((issue) => {
    const part = /^steps\[(\d+)\](?:\.(.*))?$/.exec(issue.field)
    if (!part || steps[Number(part[1])]?.type !== SEND) return issue
    const root = 'steps[' + part[1] + ']'
    const name = part[2] ?? ''
    const key = name.replace(/^config\./, '')
    const allowed =
      /^(type|config|apiUrl|apiType|authType|ruleId|execMachine|authMigrationStatus|timeoutSeconds|successCode|outParam|bodyFormat|body|policy\.(?:timeoutSeconds|onFailure|retryCount|failureTolerancePercent)|successTexts(?:\[\d+\])?|(?:bodyFields|header|receiveParams)(?:\[\d+\](?:\.(?:key|value|type))?)?)$/.test(
        key,
      )
    const message =
      key === 'apiUrl'
        ? L.serverUrl
        : key === 'authType' || key === 'ruleId'
          ? L.serverRule
          : key === 'body'
            ? L.badBody
            : L.serverField
    return { field: root + '.' + (allowed ? name : 'config'), message }
  })
  const message = err.status === 403 ? L.denied : err.status === 409 ? L.conflict : L.rejected
  return new ApiError(err.status, message, err.code, { fields })
}
