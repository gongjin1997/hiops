import type {
  ConfigItemCreateRequest,
  ConfigItemUpdateRequest,
  ConfigItemWriteResponse,
} from '@/api/schema'
import { envApi } from '@/lib/env'
import { api, buildQuery, enc, type RequestOptions } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import { loadConfigItem, loadConfigItems, type ConfigItem, type ConfigItemInput } from './api'
import { msg } from '@/i18n'
import M from './itemFormMessages.json'

export type Draft = Omit<ConfigItemInput, 'labelId'> & { labelId?: string }
type Input = ConfigItemCreateRequest | ConfigItemUpdateRequest
type Field = keyof Draft
export type FieldIssue = { name: Field; errors: string[] }
const text = (s: unknown) => (typeof s === 'string' ? s : '')
// 和 Go strings.TrimSpace 一致。键和标签按 Unicode 字符计数，值不裁剪。
export const trim = (s: unknown) => text(s).replace(/^\p{White_Space}+|\p{White_Space}+$/gu, '')
const validText = (v: unknown) => v == null || typeof v === 'string'
const invalidName = (s: string) => /[\p{Cs}\u0000-\u001f\u007f]/u.test(s)
export function keyError(raw: unknown) {
  if (invalidName(text(raw))) return M.messages.key[1]
  if (!trim(raw)) return M.messages.key[0]
  if (Array.from(trim(raw)).length > 256) return M.messages.key[2]
}

export function initialItem(
  row: ConfigItem & { type?: unknown; secretValue?: unknown; secretEncB64?: unknown },
) {
  const label = trim(row.labelId) || trim(row.confId)
  const sensitive = row.sensitive === true
  // 旧记录允许省略敏感标志。遇到矛盾的元数据不能让内容进入普通输入框。
  if (
    (row.sensitive !== undefined && typeof row.sensitive !== 'boolean') ||
    (!sensitive &&
      (trim(row.type).toLowerCase() === 'pwd' ||
        !!row.secretValue ||
        !!row.secretEncB64 ||
        !validText(row.value) ||
        (row.hasValue === true && !row.value))) ||
    !validText(row.description) ||
    !validText(row.labelId) ||
    !validText(row.confId) ||
    typeof row.key !== 'string' ||
    invalidName(label) ||
    Array.from(label).length > 128
  )
    return
  return {
    key: row.key,
    labelId: label && label !== 'default' ? label : undefined,
    sensitive,
    value: sensitive ? '' : text(row.value),
    secretValue: '',
    description: text(row.description),
  } satisfies Draft
}

// 名称和类型在本页没有控件，省略后由服务端保留自定义名称和旧类型。
// 普通值与说明则必须带回。已清空的标签有自己的键，显式写空串选择默认标签。
export function itemBody(input: Input, original?: Draft): ConfigItemInput {
  const sensitive =
    typeof input.sensitive === 'boolean' ? input.sensitive : original?.sensitive === true
  const label =
    Object.hasOwn(input, 'labelId') && input.labelId !== null && validText(input.labelId)
      ? input.labelId
      : original?.labelId
  const value = typeof input.value === 'string' ? input.value : original?.value
  const description =
    typeof input.description === 'string' ? input.description : original?.description
  return {
    key: trim(input.key),
    labelId: trim(label),
    sensitive,
    description: trim(description),
    value: sensitive ? '' : text(value),
    secretValue: sensitive ? text(input.secretValue) : '',
  }
}

// 公共写函数会对迟到的 401 立即跳转。此处先由提交者核对环境和主体，再处理本次会话失效。
export function writeItem(
  env: string,
  id: string | undefined,
  body: ConfigItemInput,
  revision?: number,
  signal?: AbortSignal,
) {
  const url = envApi(env, '/config-center/items')
  // #197 的可选状态检查先于正文解析，创建与编辑都不接受仅受理的回执。
  const options: RequestOptions = { signal, skipAuthRedirect: true, expectedStatus: id ? 200 : 201 }
  if (id) {
    if (!validRevision(revision)) throw new Error(M.original)
    options.ifMatch = `"${revision}"`
  }
  return id
    ? api.put<ConfigItemWriteResponse>(url + '/' + enc(id), body, options)
    : api.post<ConfigItemWriteResponse>(url, body, options)
}

function validRevision(revision: unknown): revision is number {
  return typeof revision === 'number' && Number.isSafeInteger(revision) && revision >= 0
}

export async function readItem(env: string, id: string, signal?: AbortSignal) {
  const row = await loadConfigItem(env, id, signal)
  if (!row) return null
  // 编辑查询缓存中仅保留表单投影，敏感项不保存原值。
  return {
    draft: validRevision(row.revision) ? initialItem(row) : undefined,
    version: row.revision,
  }
}

export function fieldFeedback(error: unknown, sensitive: boolean) {
  const fields: FieldIssue[] = []
  let notice: string | undefined
  if (!isApiError(error) || error.status !== 422) return { fields, notice: M.invalid }
  const target = sensitive ? 'secretValue' : 'value'
  const order: Field[] = ['labelId', 'key', 'sensitive', target, 'description']
  const issues = error.fieldErrors
  for (const issue of issues) {
    if (issue.field === 'name' || issue.field === 'type') notice = M.metadata
    else if (!Object.hasOwn(M.fields, issue.field)) notice ??= M.hidden
  }
  for (const name of order) {
    const messages = new Set<string>()
    for (const { field, message } of issues) {
      const mapped = field === 'secretValue' || field === 'value' ? target : field
      if (mapped !== name) continue
      const key = field as Field
      // 拒绝回显任意服务端文本，尤其是写入值、内部字段名和异常详情。
      const safe = M.messages[key].includes(message)
        ? message
        : field === 'key' && message === M.required
          ? M.messages.key[0]
          : M.fields[name]
      messages.add(safe)
    }
    if (messages.size) fields.push({ name, errors: [...messages] })
  }
  return { fields, notice: issues.length ? notice : M.invalid }
}

// #229 的写回执和兼容旧数据的列表不是同一个模型。精确检查必需字段，拒绝多余的敏感输入。
const receiptShape = {
  id: 'string',
  paramsId: 'string',
  labelId: 'string',
  confId: 'string',
  key: 'string',
  name: 'string',
  type: 'string',
  sensitive: 'boolean',
  value: 'string',
  hasValue: 'boolean',
  description: 'string',
  appId: 'string',
  updatedBy: 'string',
  updatedAt: 'string',
} satisfies {
  [K in keyof ConfigItemWriteResponse]: ConfigItemWriteResponse[K] extends boolean
    ? 'boolean'
    : 'string'
}

function isReceipt(raw: unknown): raw is ConfigItemWriteResponse {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return false
  const record = raw as Record<string, unknown>
  const fields = Object.entries(receiptShape)
  return (
    Object.keys(record).length === fields.length &&
    fields.every(([key, kind]) => Object.hasOwn(record, key) && typeof record[key] === kind)
  )
}

// Date.parse 会把 2 月 30 日等日期自动进位。先按时区偏移前的年月日核对日历。
function receiptTime(value: string) {
  const date =
    /^(\d{4})-(0[1-9]|1[012])-(0[1-9]|[12]\d|3[01])T(?:[01]\d|2[0-3]):[0-5]\d:[0-5]\d(?:\.\d+)?(?:Z|[+-](?:[01]\d|2[0-3]):[0-5]\d)$/i.exec(
      value,
    )
  if (!date) return false
  const calendar = new Date(0)
  calendar.setUTCFullYear(Number(date[1]), Number(date[2]) - 1, Number(date[3]))
  return calendar.getUTCDate() === Number(date[3])
}

export function savedId(raw: unknown, body: ConfigItemInput, expectedId?: string, appId?: string) {
  if (!isReceipt(raw)) return
  const id = trim(raw.id)
  const label = body.labelId || 'default'
  if (
    !id ||
    id !== raw.id ||
    id === '.' ||
    id === '..' ||
    invalidName(id) ||
    (expectedId && id !== expectedId)
  )
    return
  if (
    raw.paramsId !== id ||
    raw.labelId !== label ||
    raw.confId !== label ||
    raw.key !== body.key ||
    raw.sensitive !== body.sensitive ||
    raw.value !== body.value ||
    raw.description !== body.description
  )
    return
  if (
    !trim(raw.name) ||
    !trim(raw.appId) ||
    (appId && raw.appId !== appId) ||
    !trim(raw.updatedBy) ||
    invalidName(raw.updatedBy) ||
    !receiptTime(raw.updatedAt)
  )
    return
  if (body.sensitive) {
    if (raw.type !== 'pwd' || raw.value !== '') return
    // 留空编辑由服务端按加锁后的最新记录决定是否已有值，不能用旧快照推断。
    if (body.secretValue !== '' && raw.hasValue !== true) return
    if (!expectedId && body.secretValue === '' && raw.hasValue) return
  } else {
    // 旧普通项允许保留空类型及自定义类型。
    if (trim(raw.type).toLowerCase() === 'pwd' || raw.hasValue !== (body.value !== '')) return
  }
  return id
}

// 无法确认的 POST 没有可信的新编号。只按标签和键查找，不从回执取跳转地址或回显值。
export async function checkItem(
  env: string,
  id: string | undefined,
  key: string,
  labelId: string | undefined,
  signal: AbortSignal,
) {
  const result = await loadConfigItems(
    env,
    id ? { id } : { labelId: labelId || 'default', key },
    signal,
  )
  if (result.total !== 1 || result.items.length !== 1) return
  const row = result.items[0]
  if (!row) return
  if (
    id
      ? row.id !== id
      : row.key !== key ||
        (trim(row.labelId) || trim(row.confId) || 'default') !== (labelId || 'default')
  )
    return
  if (typeof row.sensitive !== 'boolean' || typeof row.hasValue !== 'boolean') return
  return { sensitive: row.sensitive, hasValue: row.hasValue }
}

// 批量粘贴只查本组已输入的键。按编码后的网址长度分批，查询串里不带值。
// 只有每批完整且每个键最多命中一次时，才允许把未命中的键当作新增。
export async function readBatchItems(
  env: string,
  labelId: string,
  keys: string[],
  signal: AbortSignal,
) {
  const target = labelId || 'default'
  const found = new Map<string, ConfigItem>()
  const incomplete = () => new Error(msg.config.paste.incomplete)
  async function fetchBatch(batch: string[]) {
    const page = await loadConfigItems(
      env,
      { labelId: target, key: batch, pageSize: batch.length },
      signal,
    )
    if (
      !Array.isArray(page?.items) ||
      page.total !== page.items.length ||
      page.items.length > batch.length
    )
      throw incomplete()
    for (const item of page.items) {
      if (
        !item?.id ||
        !batch.includes(item.key) ||
        item.labelId !== target ||
        found.has(item.key) ||
        typeof item.sensitive !== 'boolean' ||
        typeof item.hasValue !== 'boolean' ||
        !validRevision(item.revision) ||
        !initialItem(item)
      )
        throw incomplete()
      found.set(item.key, item)
    }
  }
  let batch: string[] = []
  let bytes = 0
  for (const key of keys) {
    const error = keyError(key)
    if (error) throw new Error(error)
    const size = buildQuery({ key }).length
    if (batch.length && (batch.length === 100 || bytes + size > 5200)) {
      await fetchBatch(batch)
      batch = []
      bytes = 0
    }
    batch.push(key)
    bytes += size
  }
  if (batch.length) await fetchBatch(batch)
  return found
}
