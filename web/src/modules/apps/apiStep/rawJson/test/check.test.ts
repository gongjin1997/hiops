import { expect, it } from 'vitest'
import type { TemplateStep } from '../../../api'
import { protectedRequest, requestData, validateRequest, type RequestData } from '../../input'
import { scopedRules } from '../../rules'
import L from '../../messages.json'
import { jsonProblem, limit } from '../check'
import J from '../messages.json'

const rule = {
  appId: 'a',
  id: 'rule',
  name: 'Fixture',
  authType: 'none',
  hasCredentials: false,
  httpsPrefix: 'https://example.invalid/v1',
}
const rules = scopedRules([rule], rule.appId)
const data: RequestData = {
  apiUrl: rule.httpsPrefix,
  apiType: 'POST',
  execMachine: 'local',
  ruleId: rule.id,
  authType: rule.authType,
  bodyFormat: 'json',
}
const step = (patch: Record<string, unknown>): TemplateStep => ({
  type: 'sendAPI',
  key: 's',
  name: 'demo',
  config: { ...data, ...patch },
})
const validate = (patch: Partial<RequestData>, component = false) =>
  validateRequest(step(patch), 0, { ...data, ...patch }, rules, [], component).map((e) => e.field)

const max = '["' + '界'.repeat(21844) + '"]'
const longId = '9007199254740993123456789'
it.each([
  '{\r\n "id": ' + longId + ', "a": {"list": [false, null, {"a":1}]}}\r\n',
  '[{"k":1},{"k":2},[0,{"k":false}]]',
  '{"k":"\\"x\\": \\""}',
  '{"__proto__":{"constructor":1}}',
  max,
  '['.repeat(32) + '0' + ']'.repeat(32),
])('保留对象、数组、转义文本、原数字及边界 %#', (body) => {
  expect(jsonProblem(body)).toBeUndefined()
  expect(requestData(step({ body }))?.body === body).toBe(true)
  expect(validate({ body })).toEqual([])
})

it('UTF-8 上限包括前后空白与换行', () => {
  expect(new TextEncoder().encode(max).length).toBe(limit)
  expect(jsonProblem(max + '\n')).toBe(J.tooLong)
  expect(validate({ body: max + ' ' })).toContain('steps[0].config.body')
})

it.each([
  ['', J.invalid],
  ['    ', J.invalid],
  ['{]', J.invalid],
  ['{"a":1,}', J.invalid],
  ['{} []', J.invalid],
  ['1e400', J.invalid],
  ['[01]', J.invalid],
  ['[{"a":1,"\\u0061":2}]', J.duplicate],
  ['{"x":{"a":0,"a":1}}', J.duplicate],
  ['{"__proto__":1,"__proto__":2}', J.duplicate],
  ['{"\\u0061":null,"a":2}', J.duplicate],
  ['["\\ud800"]', J.invalid],
  ['{"x":"${value}"}', J.dynamic],
  ['[${ref}]', J.dynamic],
  ['{"\\u0024{ref}":"a"}', J.dynamic],
  ['['.repeat(33) + '0' + ']'.repeat(33), J.depth],
])('拒绝格式错误、重复键、动态值及过深嵌套 %#', (body, message) => {
  expect(jsonProblem(body)).toBe(message)
  if (body) {
    expect(requestData(step({ body }))).toBeUndefined()
    expect(validate({ body })).toContain('steps[0].config.body')
  }
})

it.each([
  'password',
  'X-Api-Key',
  'clientSecret',
  'access_token',
  'credentials',
  'Authorization',
  'coo\\u006bie',
])('递归检查解码后的受保护键 %#', (key) => {
  const body = '[{"list":[{"' + key + '":0}]}]'
  expect(jsonProblem(body)).toBe(L.protected)
  expect(protectedRequest(step({ body }))).toBe(L.legacy)
})

it('阻止受保护值，错误不含输入', () => {
  const token = crypto.randomUUID()
  for (const body of ['["B\\u0065arer ' + token + '"]', '{"x":"mysql' + '://' + token + '"}']) {
    expect(
      jsonProblem(body) === L.protected && !JSON.stringify(validate({ body })).includes(token),
    ).toBe(true)
  }
})

it.each([
  { bodyFields: [] },
  { bodyFields: [{ key: 'a', type: 'boolean', value: false }] },
  { bodyFormat: 'form' },
  { bodyFormat: 'none' },
  { bodyFormat: 'raw' },
  { bodyFormat: undefined },
  { apiType: 'GET' },
  { execMachine: 'remote' },
  { authMigrationStatus: 'pending' },
  { other: true },
  { body: { x: true } },
  { body: ['a'] },
])('原值边界保持隐藏 %#', (patch) => {
  expect(requestData(step({ body: '[]', ...patch }))).toBeUndefined()
})

it('普通模板和组件分别保护，执行规则及请求头继续核验', () => {
  const body = '[1]'
  expect(protectedRequest(step({ body }), true)).toBe(L.legacy)
  expect(validate({ body }, true)).toContain('steps[0].config.body')
  expect(validate({ body, apiType: 'GET' })).toContain('steps[0].config.bodyFormat')
  expect(validate({ body, bodyFields: [] })).toContain('steps[0].config.body')
  expect(validate({ body, authType: 'basic' })).toContain('steps[0].config.ruleId')
  expect(validate({ body, apiUrl: rule.httpsPrefix + 'bad' })).toContain('steps[0].config.apiUrl')
  expect(validate({ body, header: [{ key: 'Content-Type', value: 'text/plain' }] })).toContain(
    'steps[0].config.header[0].value',
  )
})
