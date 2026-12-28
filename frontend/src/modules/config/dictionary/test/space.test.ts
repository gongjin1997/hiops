import { afterEach, expect, it, vi } from 'vitest'
import { api } from '@/lib/request/client'
import { ApiError } from '@/lib/request/errors'
import type { DictItem, DictSpace } from '../../api'
import type { Access } from '../access'
import { confirmRows, hierarchy, receipt, rejection, safeItem } from '../model'
import { exportBook, importBook, readSpace, validFile } from '../service'

const s: Access = { env: 'demo', space: 'platform', current: () => true, write: true, key: 'demo' }
const signal = new AbortController().signal
const row = (i: number, ns: DictSpace = 'platform'): DictItem => ({
  namespace: ns,
  id: ns + i,
  code: 'key' + i,
  name: 'label' + i,
  parentCode: i <= 1 ? '0' : 'key1',
})
const batch = (from: number, size: number) => Array.from({ length: size }, (_, i) => row(i + from))
afterEach(() => vi.restoreAllMocks())

it.each([0, 1, 499, 500, 501, 1000, 1001])(
  'reads all %i rows in order and stops',
  async (total) => {
    const read = vi.spyOn(api, 'get').mockImplementation(async (_, opts) => {
      const page = Number(opts!.query!.page)
      expect(opts!.query).toEqual({ namespace: s.space, page, limit: 500 })
      return {
        environmentId: s.env,
        namespace: s.space,
        items: batch((page - 1) * 500 + 1, Math.min(500, total - (page - 1) * 500)),
        total,
        page,
      }
    })
    const result = await readSpace(s, signal)
    expect(result.items.map((r) => r.id)).toEqual(batch(1, total).map((r) => r.id))
    expect(read).toHaveBeenCalledTimes(Math.max(Math.ceil(total / 500), 1))
  },
)
it.each([
  { total: 501, items: batch(1, 1), page: 2 },
  { total: 501, items: batch(501, 1), page: 1 },
  { total: 501, items: [], page: 2 },
  { total: 502, items: batch(501, 2), page: 2 },
  { total: 501, items: [row(501, 'delivery')], page: 2 },
  { total: 501, items: [row(501)], page: 2, environmentId: 'other' },
])('rejects inconsistent page %# without publishing partial rows', async (last) => {
  vi.spyOn(api, 'get')
    .mockResolvedValueOnce({
      environmentId: s.env,
      namespace: s.space,
      items: batch(1, 500),
      page: 1,
      total: 501,
    })
    .mockResolvedValueOnce({ environmentId: s.env, namespace: s.space, ...last })
  await expect(readSpace(s, signal)).rejects.toThrow()
})
it('stops after identity changes', async () => {
  const active = { ...s }
  const read = vi.spyOn(api, 'get').mockImplementation(async () => {
    active.current = () => false
    return { items: batch(1, 500), page: 1, total: 501 }
  })
  await expect(readSpace(active, signal)).rejects.toThrow()
  expect(read).toHaveBeenCalledTimes(1)
})
it.each(['platform', 'delivery'] as const)(
  'links %s children to the parent code in arbitrary order',
  (ns) => {
    const parent = row(1, ns),
      child = row(2, ns),
      sub = { ...row(3, ns), parentCode: child.code }
    const h = hierarchy([sub, child, parent])
    expect(h.roots).toEqual([parent])
    expect(h.children(parent)).toEqual([child])
    expect(h.branch(sub)).toEqual([sub, child, parent])
  },
)
it('requires an explicit parent code for roots and children', () => {
  expect(() => safeItem({ ...row(1), parentCode: '' }, s.space)).toThrow()
  expect(() => safeItem({ ...row(1), code: '0' }, s.space)).toThrow()
})
it.each(['secret', ' password ', 'PWD', 'encrypted'])('redacts protected %s fields', (type) => {
  expect(
    safeItem(
      {
        ...row(1),
        type,
        value: 'x',
        extValue1: 'x',
        extValue3: 'x',
        remark: 'x',
        description: 'x',
      },
      s.space,
    ),
  ).toEqual({ ...row(1), type, encrypted: true })
})
it.each(['value', 'extValue1', 'extValue2', 'extValue3', 'extValue4', 'description', 'remark'])(
  'removes all values if %s contains protected data',
  (k) => {
    for (const prefix of ['AESGCM:', 'SM4GCM:']) {
      const result = safeItem(
        { ...row(2), value: 'x', description: 'x', [k]: 'example ' + prefix },
        s.space,
      )
      expect(result).toEqual({ ...row(2), encrypted: true })
      expect(result).not.toHaveProperty('value')
    }
  },
)
it('skips hidden content even if the server returns an unknown property', () => {
  const raw = { ...row(3), encrypted: true, value: 'x', extra: 'x' }
  expect(safeItem(raw, s.space)).toEqual({ ...row(3), encrypted: true })
})
it('requires the same row id and code for every imported item', () => {
  const items = batch(1, 2).map(({ id, code }, i) => ({ id, code, row: i + 2 }))
  const result = { imported: 2, items, environmentId: s.env, namespace: s.space }
  const checked = receipt(result, s.env, s.space)
  expect(() => confirmRows(checked, [row(2), row(1)])).not.toThrow()
  expect(() => confirmRows(checked, [row(1), { ...row(2), id: 'wrong' }])).toThrow()
  expect(() => receipt(result, 'another', s.space)).toThrow()
  expect(() => receipt(result, s.env, 'delivery')).toThrow()
  expect(() => receipt({ ...result, imported: 1 }, s.env, s.space)).toThrow()
  expect(() => receipt({ ...result, items: [items[1], items[1]] }, s.env, s.space)).toThrow()
})
it.each([0, 1, 16 * 1024 * 1024, 16 * 1024 * 1024 + 1])('checks workbook bytes %i', (size) => {
  expect(validFile({ name: 'book.XLSX', size } as File)).toBe(size > 0 && size <= 16 * 1024 * 1024)
  expect(validFile({ name: 'book.xls', size } as File)).toBe(false)
})
it('rejects writes without write permission and exports after leaving', async () => {
  const post = vi.spyOn(api, 'post'),
    read = vi.spyOn(api, 'get')
  await expect(
    importBook({ ...s, write: false }, new File(['x'], 'test.xlsx'), signal),
  ).rejects.toThrow()
  await expect(exportBook({ ...s, current: () => false }, signal)).rejects.toThrow()
  expect(post).not.toHaveBeenCalled()
  expect(read).not.toHaveBeenCalled()
})
it('labels the exact worksheet row without adding offsets', () => {
  const errors = rejection(
    new ApiError(422, '', '', {
      fields: [
        { field: 'rows[2].parentCode', message: 'parent' },
        { field: 'rows[12].encrypted', message: 'encrypted' },
        { field: 'file', message: 'file' },
      ],
    }),
  )
  expect(errors).toEqual([
    '工作表第 2 行 父编码 parent',
    '工作表第 12 行 是否加密 encrypted',
    '工作簿文件 file',
  ])
})
it('does not echo unknown or protected error text', () => {
  const errors = rejection(
    new ApiError(422, '', '', {
      fields: [
        { field: 'rows[2].other', message: 'internal' },
        { field: 'rows[3].name', message: 'SM4GCM:' },
      ],
    }),
  )
  expect(errors.join(' ')).not.toMatch(/internal|SM4GCM/)
})
