import { msg } from '@/i18n'
import { isApiError } from '@/lib/request/errors'
import type { GatewayParameter } from './api'
import T from './tags/messages.json'
import { TagReadError } from './tags/value'
import M from './gatewayMessages.json'
import { type FormInstance, internalError } from '@/kit'

// 提交和错误定位共用过滤条件。保留草稿中的空行，响应下标只计算真正发出的行。
export function ruleRows(parameters: GatewayParameter[] = []) {
  return parameters.flatMap((row, index) =>
    row?.source?.trim() || row?.target?.trim() || row?.name?.trim() || row?.value?.trim()
      ? [{ row, index }]
      : [],
  )
}

export function ruleParameters(parameters?: GatewayParameter[]) {
  return ruleRows(parameters).map(({ row }) => {
    const type = row.type || 'config'
    const target = row.target?.trim()
    const desc = row.desc
    if (type === 'static' || type === 'config') {
      return { type, name: row.name?.trim(), target, value: row.value ?? '', desc }
    }
    const source = row.source?.trim()
    if (type === 'mapping') return { type, source, target, name: row.name, value: row.value, desc }
    return { type, source, target, desc }
  })
}

export function queryTags(keys: string[] = []) {
  return keys.flatMap((key, index) => (key.trim() ? [{ key: key.trim(), index }] : []))
}

type Path = (string | number)[]
type Field = { name: Path; errors: string[] }
const validation = new Set(M.validation)

function globalError(error: unknown) {
  if (error instanceof TagReadError) return T.unverified
  const failure = internalError(error)
  if (failure) return failure.content ?? failure.text
  if (!isApiError(error)) return M.unavailable
  switch (error.status) {
    case 0:
      return msg.common.errors.network
    case 400:
    case 422:
      return M.badInput
    case 401:
      return msg.common.errors.sessionEnded
    case 403:
      return [M.protectedHeader, M.forbiddenHeader].includes(error.message)
        ? error.message
        : M.denied
    case 404:
      return M.missing
    case 409:
      return [M.revision, M.duplicate].includes(error.message) ? error.message : M.conflict
    default:
      return M.unavailable
  }
}

// 只向已挂载的控件写错误，不用响应中的键拼装 NamePath、选择器或提示。
// 消息可能含地址、请求头或参数原值，只显示契约中的固定提示和本地文案。
export function gatewayErrors(
  form: FormInstance,
  error: unknown,
  submitted: object,
  lockedAlias = false,
) {
  const fields = new Map<string, Field>()
  if (
    !isApiError(error) ||
    error.status !== 422 ||
    !Array.isArray(error.details.fields) ||
    !error.details.fields.length
  ) {
    return { fields: [], notice: globalError(error) }
  }

  const controls = new Map(form.getFieldsError().map(({ name }) => [name.join('.'), name]))
  // 表单仓库也保留了已收起的值，索引以本次 onFinish 的实际快照为准。
  const rows = ruleRows(
    'parameters' in submitted && Array.isArray(submitted.parameters) ? submitted.parameters : [],
  )
  const tags = queryTags(
    'queryKeys' in submitted && Array.isArray(submitted.queryKeys) ? submitted.queryKeys : [],
  )
  const labels = 'tags' in submitted && Array.isArray(submitted.tags) ? submitted.tags : []
  const apps =
    'authAppIds' in submitted && Array.isArray(submitted.authAppIds) ? submitted.authAppIds : []
  let notice: string | undefined

  for (const issue of error.details.fields) {
    const field = typeof issue?.field === 'string' ? issue.field : ''
    let text: string = validation.has(issue?.message) ? issue.message : M.invalid
    let target: Path | undefined
    if (field === 'tags' || /^tags\[\d+\]$/.test(field))
      text = issue?.message === T.wrong ? T.wrong : T.invalid
    const param = /^parameters\[(0|[1-9]\d*)\](?:\.(type|source|target|name|value|desc))?$/.exec(
      field,
    )
    const tag = /^(queryKeys|authAppIds|tags)\[(0|[1-9]\d*)\]$/.exec(field)
    if (param) {
      const index = rows[Number(param[1])]?.index
      if (index !== undefined) {
        const cell = param[2]
        const mounted =
          cell && cell !== 'desc' && controls.get(['parameters', index, cell].join('.'))
        target = mounted || controls.get(['parameters', index, 'type'].join('.'))
        if (!mounted && text === M.invalid) text = M.mapping
      }
    } else if (tag) {
      const i = Number(tag[2])
      const index =
        tag[1] === 'queryKeys'
          ? tags[i]?.index
          : i < (tag[1] === 'tags' ? labels : apps).length
            ? i
            : undefined
      if (index !== undefined) {
        target = controls.get(tag[1])
        text = M.position.replace('{n}', String(index + 1)) + msg.common.titleSep + text
      }
    } else if (
      field === 'default' &&
      issue.message === M.defaultDisabled &&
      controls.has('service')
    ) {
      target = controls.get('enabled')
      text = M.defaultDisabled
    } else if (field === 'alias' && lockedAlias) {
      notice = M.lockedAlias
      continue
    } else if (controls.has('needAuthorize') && /^authServiceAccounts(?:\[\d+\])?$/.test(field)) {
      target = controls.get('authServiceAccounts')
      text = M.account
      if (!target) {
        notice = M.account
        continue
      }
    } else if (/^[a-zA-Z]+$/.test(field)) {
      target = controls.get(field === 'upstreamAlias' ? 'service' : field)
    }
    if (!target) {
      notice ??= M.unknown
      continue
    }
    const key = target.join('.')
    const entry = fields.get(key) ?? { name: target, errors: [] }
    if (!entry.errors.includes(text)) entry.errors.push(text)
    fields.set(key, entry)
  }
  return { fields: [...fields.values()], notice }
}
