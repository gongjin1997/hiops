import { expect, it } from 'vitest'
import { ApiError } from '@/lib/request/errors'
import { refusal } from '../paramImport/api'
import { bodyLimit, sample } from '../paramImport/file'
import { conflicts, parseParameters, type ParamKind } from '../paramImport/validate'
import L from '../paramImport/messages.json'

const csv = (text: string, kind: ParamKind = 'global') => parseParameters(text, 'csv', 'lab', kind)
const json = (data: unknown, kind: ParamKind = 'global') =>
  parseParameters(JSON.stringify(data), 'json', 'lab', kind)
const first = { key: 'cache.timeout', value: '0' }

it.each(['global', 'service'] as const)('下载的 %s 示例可原样导入当前环境和全部范围', (kind) => {
  const parsed = csv(sample(kind), kind)
  expect(parsed.issues).toEqual([])
  expect(parsed.batch?.items.map((item) => item.appid)).toEqual(['lab', 'ALL'])
  expect(parsed.batch?.items[0].description).toBe('example, local')
  expect(parsed.batch?.locations).toEqual(['第 2 行', '第 3 行'])
})

it('带 BOM、引号、逗号、空行和换行的 CSV 以物理起始行定位，值不裁剪', () => {
  const result = csv(
    '\uFEFFkey,value,sensitive,description\r\n\r\n a ,"  ""x,y""\r\nz  ",true, ok \r\nb,,,\r\n',
  )
  expect(result.batch).toEqual({
    locations: ['第 3 行', '第 5 行'],
    items: [
      { key: 'a', appid: 'lab', value: '  "x,y"\r\nz  ', sensitive: true, description: 'ok' },
      { key: 'b', appid: 'lab', value: '', sensitive: false, description: '' },
    ],
  })
})

it.each([
  ['', L.empty],
  ['key,value\n', L.empty],
  ['key,value,value\nx,y,z', L.header],
  ['key,value,unknown\nx,y,z', L.header],
  ['key,value,mapping\nx,y,z', L.header],
  ['key,value\nx,"unclosed', L.csv],
  ['key,value\nx,"a"b', L.csv],
  ['key,value\nx,a"b', L.csv],
  ['key,value\nx,a,b', L.width],
  ['key,value\nx', L.width],
  ['key\nx', L.value],
  ['key,value,sensitive\nx,1,yes', L.flag],
])('CSV 格式问题阻断整批 %#', (text, reason) => {
  const result = csv(text)
  expect(result.batch).toBeUndefined()
  expect(result.issues.join()).toContain(reason)
})

it('JSON 支持服务模型环境配置及 items，保留空串、空白和加密标记', () => {
  const rows = [
    { ...first, appid: ' aLl ', encrypt: true },
    { key: 'two', value: ' ', appid: ' lab ' },
  ]
  const result = json(rows)
  expect(result.batch).toEqual(json({ items: rows }).batch)
  expect(result.batch?.items).toEqual([
    { ...first, appid: 'ALL', description: '', sensitive: true },
    { appid: 'lab', key: 'two', value: ' ', description: '', sensitive: false },
  ])
})

it('JSON 格式、重复字段和未识别字段均不被静默覆盖', () => {
  for (const bad of [
    '{',
    'null',
    '[]',
    '{"items":1}',
    '{"items":[],"other":true}',
    '[{"key":"x","value":"one","v\\u0061lue":"two"}]',
    '{"items":[],"items":[{"key":"x","value":""}]}',
  ]) {
    expect(parseParameters(bad, 'json', 'lab', 'global').batch).toBeUndefined()
  }
  const literal = '{"value":"a","value":"b"}'
  expect(json([{ ...first, value: literal }]).batch?.items[0].value).toBe(literal)
  expect(json([{ ...first, extra: 'dont-print' }]).issues).toEqual(['第 1 项 · ' + L.unknown])
  expect(json([{ ...first, mapping: 'a', encrypt: true }], 'service').issues.join()).toContain(
    L.unknown,
  )
})

it.each([
  [null, L.record],
  [{ key: 'a' }, L.value],
  [{ ...first, value: 0 }, L.value],
  [{ ...first, value: null }, L.value],
  [{ ...first, value: '\0' }, L.value],
  [{ ...first, encrypt: 'true' }, L.flag],
  [{ ...first, sensitive: null }, L.flag],
  [{ ...first, encrypt: true, sensitive: false }, L.flag],
  [{ ...first, appid: 'other' }, L.scope],
  [{ ...first, appid: null }, L.scope],
  [{ ...first, description: 12 }, L.description],
  [{ ...first, key: '中文' }, L.key],
  [{ ...first, key: 'x y' }, L.key],
  [{ ...first, key: 'x'.repeat(65) }, L.key],
  [{ ...first, description: 'a'.repeat(256) }, L.description],
  [{ ...first, value: 'a'.repeat(8193) }, L.value],
] as const)('逐项校验类型、字符、长度与当前范围 %#', (row, reason) => {
  const result = json([{ key: 'ok', value: 'fine' }, row])
  expect(result.batch).toBeUndefined()
  expect(result.issues[0]).toContain('第 2 项')
  expect(result.issues.join()).toContain(reason)
})

it.each(['global', 'service'] as const)('普通 %s 版本串、编码文本和标点均原样交给接口', (kind) => {
  const extra = kind === 'service' ? { mapping: 'app' } : {}
  for (const value of [
    'service:v1:opaque',
    'service:v1:0',
    'service:v1:',
    'x:v1:' + 'A'.repeat(100),
    'https://example.invalid/v1/config',
    'tag:v1:sample-value',
    'k:v1:hk1',
    'YWJjZA==',
    ' x:v1:opaque ',
    '值:v1:文本',
  ]) {
    expect(json([{ ...extra, ...first, value }], kind).batch?.items[0].value).toBe(value)
  }
})

it('422 仅使用合法索引和本地字段名，去重并拒绝回显服务端内容', () => {
  const batch = csv('key,value\nfirst,"a\nb"\n\nsecond,private').batch!
  const fields = [
    'items[1].value',
    'items[1].value',
    'items[0].value',
    'items[01].value',
    'items[2].value',
    'items[-1].value',
    'items[0].private',
    'items[0].value.private',
    'items[999999999999999999999].value',
  ].map((field) => ({ field, message: 'private' }))
  const result = refusal(new ApiError(422, 'private', 'VALIDATION_FAILED', { fields }), batch)
  expect(result).toEqual({
    message: L.invalid,
    retry: false,
    issues: ['第 5 行 · value · ' + L.rejectedValue, '第 2 行 · value · ' + L.rejectedValue],
  })
  expect(JSON.stringify(result)).not.toContain('private')
})

it('单字段 422 按 JSON 位置呈现，未知字段只有本地摘要', () => {
  const batch = json([first]).batch!
  expect(
    refusal(new ApiError(422, 'private', '', { field: 'items[0].value' }), batch).issues,
  ).toEqual(['第 1 项 · value · ' + L.rejectedValue])
  expect(refusal(new ApiError(422, 'private', '', { field: 'items[1].value' }), batch)).toEqual({
    message: L.invalid,
    retry: false,
    issues: [],
  })
})

it('限制按 Unicode 码点而非 UTF-16 长度，服务名、栈名和服务键按实际字符集', () => {
  expect(
    json([{ key: 'x'.repeat(64), value: '😀'.repeat(8192), description: '😀'.repeat(255) }]).issues,
  ).toEqual([])
  const service = { mapping: ' 订单-1.主_栈 ', key: ' 连接数 ', value: '1' }
  expect(json([service], 'service').batch?.items[0]).toMatchObject({
    key: '连接数',
    mapping: '订单-1.主_栈',
  })
  for (const mapping of ['', 'a/b', 'stack@dev', 'x'.repeat(65)]) {
    expect(json([{ ...service, mapping }], 'service').issues.join()).toContain('mapping')
  }
  expect(json([{ ...service, key: 'a b' }], 'service').issues.join()).toContain('key')
})

it('环境按 appid 和 key 判重，服务按 mapping 和 key 判重，避免后行覆盖前行', () => {
  const all = { ...first, appid: 'ALL' }
  expect(json([first, all]).issues).toEqual([])
  expect(json([first, { ...first, appid: 'lab', key: ' cache.timeout ' }]).issues[0]).toContain(
    '第 2 项',
  )
  expect(
    json(
      [
        { ...first, mapping: 'a' },
        { ...all, mapping: 'b' },
      ],
      'service',
    ).issues,
  ).toEqual([])
  expect(
    json(
      [
        { ...first, mapping: 'a' },
        { ...all, mapping: ' a ' },
      ],
      'service',
    ).issues[0],
  ).toContain('第 2 项')
})

it('防止已知密参降级、服务同名参数改范围，允许密参留空保留', () => {
  const old = { key: first.key, mapping: 'svc', appid: 'lab', sensitive: true }
  const batch = json([{ ...first, mapping: 'svc', appid: 'ALL' }], 'service').batch!
  expect(conflicts(batch, [old])).toEqual([
    '第 1 项 · sensitive · ' + L.downgrade,
    '第 1 项 · appid · ' + L.move,
  ])
  expect(conflicts(json([{ ...old, value: '' }], 'service').batch!, [old])).toEqual([])
})

it('按最终 JSON 请求的 UTF-8 字节数限制 2 MiB，恰好达限放行，超出不拆批', () => {
  const rows = Array.from({ length: 86 }, (_, i) => ({
    key: 'k' + i,
    value: '字'.repeat(i < 85 ? 8192 : 0),
  }))
  const size = new TextEncoder().encode(JSON.stringify({ items: json(rows).batch!.items })).length
  rows[85].value = 'x'.repeat(bodyLimit - size)
  expect(json(rows).issues).toEqual([])
  rows[85].value += 'x'
  expect(json(rows).issues).toEqual([L.bodySize])
})

it.each([
  [400, L.invalid],
  [401, L.denied],
  [403, L.denied],
  [409, L.conflict],
  [413, L.bodySize],
  [422, L.invalid],
  [500, L.uncertain],
  [0, L.uncertain],
] as const)('服务端 %i 错误不回显原文', (status, label) => {
  const result = refusal(new ApiError(status, 'secret'), json([first]).batch!)
  expect(result.message).toBe(label)
  expect(result.retry).toBe(status === 0 || status >= 500)
  expect(JSON.stringify(result)).not.toContain('secret')
})
