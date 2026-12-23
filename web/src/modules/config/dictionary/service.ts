import { envApi } from '@/lib/env'
import { api, type RequestOptions } from '@/lib/request/client'
import type { DictItem, DictSpace } from '../api'
import { check, type Access } from './access'
import { belongs, receipt, safeItem, type Receipt } from './model'
import L from './messages.json'

const limit = 500
type Page = {
  items: DictItem[]
  page: number
  total: number
  namespace?: DictSpace
  projectId?: string
}
function root(s: Access) {
  return envApi(s.env, '/dictionaries')
}
function options(s: Access, signal: AbortSignal, extra: RequestOptions) {
  return {
    signal,
    query: { namespace: s.space },
    ...extra,
    get skipAuthRedirect() {
      return signal.aborted || !s.current()
    },
  }
}

// A parent may be on a later page. Publish only the complete namespace to the editor.
export async function readSpace(s: Access, signal: AbortSignal) {
  const items: DictItem[] = []
  const ids = new Set<string>()
  const codes = new Set<string>()
  let total: number | undefined
  for (let page = 1; ; page++) {
    check(s, signal)
    const result = await api.get<Page>(
      root(s),
      options(s, signal, {
        query: { namespace: s.space, page, limit },
        expectedStatus: 200,
        headers: { 'Cache-Control': 'no-store' },
      }),
    )
    check(s, signal)
    if (
      !belongs(s.env, result) ||
      (result.namespace !== undefined && result.namespace !== s.space) ||
      result.page !== page ||
      !Number.isSafeInteger(result.total) ||
      result.total < 0 ||
      (total !== undefined && total !== result.total) ||
      !Array.isArray(result.items) ||
      result.items.length !== Math.min(limit, result.total - items.length)
    )
      throw new Error(L.invalid)
    total = result.total
    for (const raw of result.items) {
      const row = safeItem(raw, s.env, s.space)
      if (ids.has(row.id) || codes.has(row.code)) throw new Error(L.invalid)
      ids.add(row.id)
      codes.add(row.code)
      items.push(row)
    }
    if (items.length === total) return { items, total }
  }
}

export const validFile = (file?: File): file is File =>
  !!file && /\.xlsx$/i.test(file.name) && file.size > 0 && file.size <= 16 * 1024 * 1024

export async function importBook(s: Access, file: File, signal: AbortSignal) {
  check(s, signal, true)
  if (!validFile(file)) throw new Error(L.select)
  const form = new FormData()
  form.append('file', file)
  const response = await api.post<Receipt>(
    root(s) + '/import',
    form,
    options(s, signal, { expectedStatus: 201 }),
  )
  check(s, signal, true)
  return receipt(response, s.env, s.space)
}

export async function exportBook(s: Access, signal: AbortSignal) {
  check(s, signal)
  const blob = await api.get<Blob>(
    root(s) + '/export',
    options(s, signal, {
      responseType: 'blob',
      expectedStatus: 200,
      headers: { 'Cache-Control': 'no-store' },
    }),
  )
  if (
    blob.type.split(';')[0] !==
      'application/vnd.openxmlformats-officedocument.spreadsheetml.sheet' ||
    (await blob.slice(0, 4).text()) !== 'PK\u0003\u0004'
  )
    throw new Error(L.exportError)
  check(s, signal)
  const link = document.createElement('a')
  link.href = URL.createObjectURL(blob)
  link.download = 'dictionary-' + s.space + '.xlsx'
  link.click()
  window.setTimeout(() => URL.revokeObjectURL(link.href), 30000)
}
