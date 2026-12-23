import { msg } from '@/i18n'
import type { GatewayRule } from '../api'
import L from './messages.json'

export type Action = 'grant' | 'delete' | 'export'
export type Item = Pick<GatewayRule, 'id' | 'revision'>
type Receipt = { action: string; items: (Item & { changed: boolean })[] }

export const item = ({ id, revision }: Item): Item => ({ id, revision })

export function validate(data: { items: GatewayRule[]; total: number }) {
  if (
    !Array.isArray(data?.items) ||
    data.total !== data.items.length ||
    new Set(data.items.map((r) => r?.id)).size !== data.total ||
    data.items.some(
      (r) =>
        !r ||
        typeof r.id !== 'string' ||
        !r.id.trim() ||
        !Number.isSafeInteger(r.revision) ||
        r.revision < 1 ||
        typeof r.name !== 'string' ||
        typeof r.method !== 'string',
    )
  )
    throw new Error(L.invalid)
  return data
}

// 表格的 onChange 只提供当前页。保留其他页的选择，按原编号及勾选时修订确认。
export function mergePage(selected: Item[], page: GatewayRule[], checked: Set<string>) {
  const visible = new Set(page.map((row) => row.id))
  const previous = new Set(selected.map((r) => r.id))
  const retained = selected.filter((r) => !visible.has(r.id) || checked.has(r.id))
  return [...retained, ...page.filter((r) => checked.has(r.id) && !previous.has(r.id)).map(item)]
}

export function matching(items: Item[], list: GatewayRule[]) {
  const byId = new Map(list.map((row) => [row.id, row]))
  return items.map((pick) => {
    const row = byId.get(pick.id)
    if (!row || row.revision !== pick.revision) throw new Error(L.changed)
    return row
  })
}

export function payload(
  action: Exclude<Action, 'export'>,
  rows: GatewayRule[],
  applications: string[],
) {
  const items = rows.map(item)
  if (!items.length || items.length > 200 || new Set(items.map((r) => r.id)).size !== items.length)
    throw new Error(L.limit)
  if (action === 'delete') return { action, items }
  const authAppIds = [...new Set(applications)]
  if (!authAppIds.length || authAppIds.some((id) => !id.trim())) throw new Error(L.missing)
  return { action, items, authAppIds, needAuthorize: true }
}

function grants(row: GatewayRule) {
  return (row.authAppIds ?? []).map((v) => v.appid).filter((v): v is string => !!v)
}

export function confirmed(
  request: ReturnType<typeof payload>,
  result: Receipt,
  old: GatewayRule[],
  latest: GatewayRule[],
) {
  const rows = new Map(latest.map((r) => [r.id, r]))
  if (
    result?.action !== request.action ||
    !Array.isArray(result.items) ||
    result.items.length !== old.length
  )
    return
  const replies = new Map(result.items.map((r) => [r?.id, r]))
  let changed = 0
  for (const before of old) {
    const reply = replies.get(before.id),
      row = rows.get(before.id)
    if (!reply || typeof reply.changed !== 'boolean') return
    if (request.action === 'delete') {
      if (!reply.changed || reply.revision !== before.revision || row) return
    } else {
      if (
        !row?.needAuthorize ||
        reply.revision !== before.revision + Number(reply.changed) ||
        row.revision !== reply.revision
      )
        return
      const original = new Set(grants(before)),
        after = new Set(grants(row))
      if ([...original, ...request.authAppIds].some((id) => !after.has(id))) return
      if (
        !reply.changed &&
        (!before.needAuthorize || request.authAppIds.some((id) => !original.has(id)))
      )
        return
    }
    if (reply.changed) changed++
  }
  return changed
}
export type { Receipt }

function quote(raw: string) {
  const text = raw.replace(/[\r\n\t\0]/g, ' ')
  return (
    '"' +
    (/^[\s\u200B-\u200F]*[=+@\-＝＋＠－]/u.test(text) ? "'" : '') +
    text.replaceAll('"', '""') +
    '"'
  )
}

export function csv(rows: GatewayRule[]) {
  const R = msg.api.rules
  const header = [
    L.id,
    R.cols.name,
    R.form.app,
    R.cols.method,
    R.cols.path,
    R.cols.auth,
    R.cols.status,
    L.revision,
    R.cols.updatedAt,
  ]
  const lines = rows.map((r) => [
    r.id,
    r.name,
    r.appId ?? '',
    r.method,
    r.path?.startsWith('/') && !r.path.startsWith('//') ? r.path.split(/[?#]/)[0] : '',
    r.needAuthorize ? R.authRequired : R.authOpen,
    r.enabled ? msg.api.common.enabled : msg.api.common.disabled,
    String(r.revision),
    r.updatedAt ?? '',
  ])
  return (
    '\uFEFF' + [header, ...lines].map((cells) => cells.map(quote).join(',')).join('\r\n') + '\r\n'
  )
}

export function save(rows: GatewayRule[]) {
  const url = URL.createObjectURL(new Blob([csv(rows)], { type: 'text/csv;charset=utf-8' }))
  try {
    const a = document.createElement('a')
    a.download = L.file
    a.href = url
    a.click()
  } finally {
    window.setTimeout(() => URL.revokeObjectURL(url), 1000)
  }
}
