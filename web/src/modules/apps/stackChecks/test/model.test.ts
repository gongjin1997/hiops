import { expect, it } from 'vitest'
import { checked, errors, numeric, replaceable, switchType, type Draft } from '../model'

const tcp = {
  id: 'id1',
  name: 'tcp',
  checkType: 'tcp',
  config: { host: 'tcp.invalid', port: 443 },
  timeoutSeconds: 15,
}
const process = {
  name: 'process',
  checkType: 'process',
  config: { processName: 'sample', minInstances: 1 },
  timeoutSeconds: 1,
}
it.each([1, 120])('行级超时 %i 秒可保存', (timeoutSeconds) => {
  const rows = [
    { ...tcp, timeoutSeconds },
    { ...process, timeoutSeconds },
  ]
  expect(checked(rows)).toEqual(rows)
})
it.each(['', '0', '-1', '1.5', '121', '300', '301', '1e2', ' 2', 'NaN'])(
  '不修剪、截断或替换非法超时 %#',
  (value) => {
    const row = { ...tcp, timeoutSeconds: numeric(value) }
    expect(checked([row])).toBeUndefined()
    expect(String(row.timeoutSeconds)).toBe(value)
  },
)
it.each([1, 65535])('合法端口 %i', (port) => {
  const row = { ...tcp, config: { ...tcp.config, port: numeric(String(port)) } }
  expect(checked([row])?.[0].config.port).toBe(port)
})
it.each(['', '0', '65536', '-1', '2.4', '1x', '0x10'])('非法端口 %#', (port) => {
  expect(checked([{ ...tcp, config: { ...tcp.config, port: numeric(port) } }])).toBeUndefined()
})
it.each(['', ' ', 'a/b', 'a b', 'x\t1', 'a\0b'])('拒绝不合法主机 %#', (host) => {
  expect(checked([{ ...tcp, config: { ...tcp.config, host } }])).toBeUndefined()
})
it.each([
  { processName: 'name' },
  { processPattern: 'pattern' },
  { processName: 'name', processPattern: 'pattern' },
])('名称与规则至少一个，保留原文 %#', (config) => {
  const r = { ...process, config: { ...config, minInstances: 1000 } }
  expect(checked([r])).toEqual([r])
})
it.each(['', '0', '1001', '-2', '1.4'])('最少实例数越界或不是整数 %#', (value) => {
  expect(
    checked([{ ...process, config: { processPattern: 'x', minInstances: numeric(value) } }]),
  ).toBeUndefined()
})
it('都为空或只有空白不能提交', () => {
  expect(
    checked([{ ...process, config: { processName: ' ', processPattern: '', minInstances: 1 } }]),
  ).toBeUndefined()
})
it('更换类型仅重建目标字段，保留行级值与原指定主机', () => {
  const old = { ...tcp, config: { ...tcp.config, targetHosts: ['fixture'] } }
  const p = switchType(old, 'process')
  expect(p).toEqual({
    ...old,
    checkType: 'process',
    config: { minInstances: 1, targetHosts: ['fixture'] },
  })
  expect(switchType(p, 'tcp')).toEqual({ ...old, config: { host: '', targetHosts: ['fixture'] } })
  expect(old.config.port).toBe(443)
})
it.each([
  { checkType: 'future' },
  { config: null },
  { config: [] },
  { config: { host: { name: 'x' } } },
  { config: { targetHosts: 42 } },
  { config: { host: 'host', port: 443, extra: true } },
])('不清空无法识别的存量配置 %#', (patch) => {
  const original = { ...tcp, ...patch } as unknown as Draft
  expect(replaceable(original)).toBe(false)
  expect(switchType(original, 'process')).toBe(original)
})
it('名称不为空、不重复且不超长，每组至多 64 项', () => {
  const a = Array.from({ length: 65 }, (_, i) => ({ ...tcp, name: 'row' + i }))
  expect(checked(a)).toBeUndefined()
  expect(checked(a.slice(1))).toHaveLength(64)
  expect(errors(tcp, [tcp, { ...tcp, name: 'tcp ' }]).name).toBeTruthy()
  expect(checked([{ ...tcp, name: ' ' }])).toBeUndefined()
  expect(checked([{ ...tcp, name: '字'.repeat(65) }])).toBeUndefined()
})
