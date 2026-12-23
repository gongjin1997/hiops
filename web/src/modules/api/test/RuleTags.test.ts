import { expect, it } from 'vitest'
import type { GatewayRule } from '../api'
import { hasTag, labels, tagInput, trimTag, validTag } from '../tags/value'
import { matchesReceipt, preserveGrants } from '../tags/save'

const rule: GatewayRule = {
  id: 'r',
  revision: 3,
  appId: 'application',
  name: '无标签',
  description: 'blue',
  queryKeys: ['blue'],
  method: 'GET',
  path: '/blue',
  upstreamAlias: 'blue',
  isLimit: false,
  perMinute: 0,
  perHour: 0,
  perDay: 0,
  enabled: true,
  default: false,
  createdAt: '',
  updatedAt: '',
  needAuthorize: true,
  authAppIds: [{ appid: 'keep', createdTime: 'original' }],
}
it('仅用正式标签，旧记录、缺字段、描述和查询键均不补标签', () => {
  expect(labels(rule.tags)).toEqual([])
  expect(hasTag(rule.tags, 'blue')).toBe(false)
  expect(hasTag([], 'blue')).toBe(false)
  expect(tagInput(rule.tags, [])).toEqual({})
})
it('按首次去重、区分大小写、保留标签内部空格和标点', () => {
  expect(labels([' blue ', '生产', 'blue', '100%_+', 'Blue', 'A B', 'A,B'])).toEqual([
    'blue',
    '生产',
    '100%_+',
    'Blue',
    'A B',
    'A,B',
  ])
  expect(trimTag('\u3000 生产\n')).toBe('生产')
})
it('匹配字面原值，不作子串或通配符查询', () => {
  const tags = ['blue', '100%_+']
  expect(hasTag(tags, '100%_+')).toBe(true)
  for (const value of ['Blue', 'blu', '%', '_', '+', '100']) expect(hasTag(tags, value)).toBe(false)
})
it('编辑省略与显式清空采用不同请求', () => {
  const tags = ['blue', '生产']
  expect(tagInput(tags, [' blue', '生产', 'blue'])).toEqual({})
  expect(tagInput(tags, [])).toEqual({ tags: [] })
  expect(tagInput(tags, ['生产', 'blue'])).toEqual({ tags: ['生产', 'blue'] })
  expect(tagInput(undefined, ['blue'])).toEqual({ tags: ['blue'] })
  expect(preserveGrants(rule)).toEqual({ authAppIds: [{ appid: 'keep', createdTime: 'original' }] })
})
it('150 字节按 UTF-8 计，前后空白不计入', () => {
  expect(validTag(' ' + '验'.repeat(50) + ' ')).toBe(true)
  expect(validTag('验'.repeat(50) + 'a')).toBe(false)
  expect(validTag('x'.repeat(150))).toBe(true)
  expect(validTag('x'.repeat(151))).toBe(false)
})
it.each(
  [null, [], {}, ' ', 1, 'a\0b', 'a\nb', 'a\u007fb', 'a\u0081b', '\ud800'].map((bad) => ({ bad })),
)('非法项不吞掉也不当清空 %#', ({ bad }) => {
  expect(() => labels(['blue', bad])).toThrow()
})
it('响应类型错误与未提供字段分开', () => {
  expect(() => labels(null)).toThrow()
  expect(() => labels({})).toThrow()
  expect(() => labels('blue')).toThrow()
})
it('回读同一接口、修订和完整标签才确认，缺字段不能证明清空', () => {
  const receipt = { id: 'r', revision: 3 },
    tags = ['blue', 'red']
  expect(matchesReceipt({ ...rule, tags }, receipt, tags)).toBe(true)
  expect(matchesReceipt({ ...rule, tags }, { ...receipt, id: 'elsewhere' }, tags)).toBe(false)
  expect(matchesReceipt({ ...rule, tags }, { ...receipt, revision: 2 }, tags)).toBe(false)
  expect(matchesReceipt({ ...rule, tags }, receipt, tags.slice().reverse())).toBe(false)
  expect(matchesReceipt(rule, receipt, [])).toBe(false)
  expect(matchesReceipt({ ...rule, tags: [] }, receipt, [])).toBe(true)
})
