import { expect, it } from 'vitest'
import type { GatewayRule } from '../api'
import { csv, confirmed, item, matching, mergePage, payload, validate } from '../batch/model'

const rule = (id: string, revision = 1): GatewayRule => ({
  id,
  name: 'same',
  revision,
  appId: 'original',
  method: 'GET',
  path: '/test?id=hidden',
  appKey: 'hidden-appkey',
  targetUrl: 'https://hidden.invalid',
  parameters: [{ type: 'static', value: 'hidden-value' }],
  needAuthorize: true,
  authAppIds: [{ appid: 'keep' }],
  isLimit: false,
  perDay: 0,
  perHour: 0,
  perMinute: 0,
  enabled: true,
  default: false,
  createdAt: '',
  updatedAt: '',
})
const a = rule('a'),
  b = rule('b')
const before = [a, { ...b, needAuthorize: false }]
const body = payload('grant', before, ['added', 'keep', 'added'])
const result = {
  action: 'grant',
  items: ['b', 'a'].map((id) => ({ id, revision: 2, changed: true })),
}
const after = before.map((r) => ({
  ...r,
  revision: 2,
  needAuthorize: true,
  authAppIds: [{ appid: 'added' }, { appid: 'keep' }],
}))

it('按编号跨页保留，同名独立，本页取消仅影响本页', () => {
  const first = mergePage([], [b], new Set(['b']))
  const two = mergePage(first, [a], new Set(['a']))
  expect(two).toEqual([item(b), item(a)])
  expect(mergePage(two, [a], new Set())).toEqual(first)
  expect(matching(two, before)).toEqual([before[1], a])
})
it('更新后不能静默替换已选修订', () => {
  const selected = mergePage([item(a)], after, new Set(['a']))
  expect(selected).toEqual([item(a)])
  expect(() => matching(selected, after)).toThrow()
  expect(() => matching(selected, [])).toThrow()
})
it.each([[a, a], [rule('a', 0)], [rule('')]])('拒绝错误列表 %#', (...rows) => {
  expect(() => validate({ items: rows, total: rows.length })).toThrow()
})
it('只发选中编号、修订、去重的新增授权和启用确认', () => {
  expect(body).toEqual({
    action: 'grant',
    items: [item(a), item(b)],
    authAppIds: ['added', 'keep'],
    needAuthorize: true,
  })
  expect(confirmed(body, result, before, after)).toBe(2)
  expect(
    confirmed(
      body,
      result,
      before,
      after.map((r) => ({ ...r, authAppIds: [{ appid: 'added' }] })),
    ),
  ).toBeUndefined()
  expect(confirmed(body, result, before, [after[0]])).toBeUndefined()
})
it('零变化必须已启用且授权存在', () => {
  const same = { action: 'grant', items: before.map((r) => ({ ...item(r), changed: false })) }
  const existing = payload('grant', [a, b], ['keep'])
  expect(confirmed(existing, same, [a, b], [a, b])).toBe(0)
  expect(confirmed(existing, same, before, [a, b])).toBeUndefined()
  expect(confirmed(body, same, [a, b], [a, b])).toBeUndefined()
})
it.each([
  { ...result, action: 'delete' },
  { ...result, items: [result.items[0]] },
  { ...result, items: [result.items[0], result.items[0]] },
  { ...result, items: [result.items[0], { ...result.items[1], revision: 3 }] },
])('回执不符不报成功 %#', (broken) => {
  expect(confirmed(body, broken, before, after)).toBeUndefined()
})
it('删除按原修订回执且必须重读确认两项均不存在', () => {
  const request = payload('delete', before, [])
  const receipt = { action: 'delete', items: before.map((r) => ({ ...item(r), changed: true })) }
  expect(request).toEqual({ action: 'delete', items: [item(a), item(b)] })
  expect(confirmed(request, receipt, before, [rule('other')])).toBe(2)
  expect(confirmed(request, receipt, before, [b])).toBeUndefined()
})
it('单批上限与空选、重复、无应用', () => {
  const many = Array.from({ length: 201 }, (_, i) => rule(String(i)))
  expect(payload('delete', many.slice(0, 200), []).items).toHaveLength(200)
  for (const rows of [[], [a, a], many]) expect(() => payload('delete', rows, [])).toThrow()
  expect(() => payload('grant', [a], [])).toThrow()
})
it('仅导出可见非敏感列，排除 URL 查询参数、原始凭据、配置和授权名单', () => {
  const data = csv([
    { ...a, name: '  =1+2' },
    { ...b, path: '//hidden.example/path' },
  ])
  expect(data).not.toMatch(/hidden|keep|authAppIds|appKey|parameters/)
  expect(data).toContain("'  =1+2")
  expect(data.trimEnd().split('\r\n')).toHaveLength(3)
})
