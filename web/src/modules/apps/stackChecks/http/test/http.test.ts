import { expect, it } from 'vitest'
import { checked, known, switchType } from '../../model'
import { headerError, headers, httpErrors } from '../model'
import L from '../messages.json'

const base = { url: 'https://fixture.invalid/check' }
const check = (config: Record<string, unknown>) => ({
  name: 'sample',
  checkType: 'http',
  timeoutSeconds: 12,
  config: { ...base, ...config },
})
const valid = (config: Record<string, unknown>) => checked([check(config)]) !== undefined
it.each([undefined, 'GET', 'HEAD', 'POST'])('方法及默认值 %#', (method) =>
  expect(valid({ method })).toBe(true),
)
it.each(['PATCH', 'OPTIONS', 'post', 'GET ', 'foo'])('不支持的方法 %#', (method) =>
  expect(valid({ method })).toBe(false),
)
it.each([
  [undefined, undefined],
  [100, 599],
  [204, undefined],
  [304, 304],
  [599, 599],
])('可用状态范围 %#', (min, max) => {
  expect(valid({ expectStatusMin: min, expectStatusMax: max })).toBe(true)
})
it.each([
  [undefined, 301],
  [400, 399],
  [99, 200],
  [100, 600],
  [200.2, 300],
  ['200', 300],
  [0, 0],
  [200, 0],
])('拒绝错误状态范围 %#', (min, max) => {
  expect(valid({ expectStatusMin: min, expectStatusMax: max })).toBe(false)
})
it('HEAD 不使用正文条件，旧值不可被默默清除', () => {
  const c = { method: 'HEAD', expectBodyContains: '  old ' }
  expect(httpErrors({ ...base, ...c }).body).toBe(L.conflict)
  expect(valid(c)).toBe(false)
  expect(c.expectBodyContains).toBe('  old ')
})
it('UTF-8 地址和判据分别卡 2048、1024 字节，正文不裁切空白', () => {
  const at = (prefix: string, n: number) =>
    prefix + '界'.repeat(Math.floor((n - prefix.length) / 3)) + 'x'.repeat((n - prefix.length) % 3)
  const url = at(base.url, 2048),
    body = '界'.repeat(341) + ' '
  expect(valid({ url, expectBodyContains: body })).toBe(true)
  expect(valid({ url: url + 'x' })).toBe(false)
  expect(valid({ expectBodyContains: body + 'x' })).toBe(false)
  expect(valid({ expectBodyContains: 'x\0y' })).toBe(false)
})
it.each([
  'no-scheme',
  'ftp://fixture.invalid',
  'http:/one',
  'https://',
  'https://a b/',
  'https://x/%GG',
  'http://demo.invalid\n',
])('拒绝无效地址 %#', (url) => expect(valid({ url })).toBe(false))
it('凭据、含凭据的地址与旧请求头不可见也不能被重置', () => {
  const marker = crypto.randomUUID()
  for (const cfg of [
    { url: 'https://demo:' + marker + '@fixture.invalid' },
    { url: base.url + '?token=' + marker },
    { headers: { Authorization: marker } },
    { headers: { Cookie: marker } },
    { headers: { 'X-API-Key': marker } },
    { headers: { 'X-Test': 'Bearer ' + marker } },
  ]) {
    const row = check(cfg)
    expect(known(row)).toBe(false)
    expect(checked([row])).toBeUndefined()
    expect(switchType(row, 'tcp') === row).toBe(true)
  }
})
it.each(['', 'a b', 'x\n', 'x\r', 'x:', '语言', 'x@', 'a\t'])('请求头名称无效 %#', (name) => {
  expect(headerError([{ name, value: 'v' }])).toBe(L.nameError)
})
it.each(['a\r\nb', 'a\nb', '\u0000'])('拒绝头值控制字符 %#', (value) => {
  expect(headerError([{ name: 'X-Mode', value }])).toBe(L.invalid)
})
it('头名不区分大小写查重，32/33 边界和特殊名称', () => {
  const rows = Array.from({ length: 32 }, (_, i) => ({ name: 'X-' + i, value: ' v ' }))
  expect(headerError(rows)).toBeUndefined()
  expect(headerError(rows.concat({ name: 'X-extra', value: '' }))).toBe(L.maxHeaders)
  expect(
    headerError([
      { name: 'accept', value: 'a' },
      { name: 'Accept', value: 'b' },
    ]),
  ).toBe(L.duplicate)
  expect(headers({ headers: { ['__proto__']: 'ok' } })).toEqual([
    { name: '__proto__', value: 'ok' },
  ])
})
it.each([null, [], { x: 1 }, { x: 'ok', X: 'duplicate' }])('保护无法回填的请求头 %#', (value) => {
  expect(valid({ headers: value })).toBe(false)
})
it('切换检查类型不带入 HTTP 字段', () => {
  const old = check({
    method: 'POST',
    headers: { 'X-Demo': 'v' },
    expectStatusMin: 204,
    expectBodyContains: 'ready',
  })
  expect(switchType(old, 'tcp').config).toEqual({ host: '' })
  expect(switchType(old, 'process').config).toEqual({ minInstances: 1 })
  expect(switchType(old, 'script').config).toEqual({ scriptName: '' })
})
