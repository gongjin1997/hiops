import { expect, it } from 'vitest'
import type { FlowStepSpec } from '@/api/schema'
import { graphOK, sameSteps, schedulable } from '../../deploySteps/model'
import { validDeclaration, validKind, rename, sameDeclaration } from '../model'

const declaration = {
  template: 'Redis',
  version: '7.4.12',
  instance: 'cache',
  action: 'install' as const,
  host: 'first',
  parameters: { PORT: '16379', HOST: '127.0.0.1' },
}
const steps: FlowStepSpec[] = [
  { key: 'db', kind: 'foundation', foundation: declaration, after: [] },
  { key: 'manual', kind: 'checkpoint', after: ['db'] },
  { key: 'approve', kind: 'checkpoint', after: ['db', 'manual'] },
]
it('校验软件声明和互斥输入，复用不能换目标', () => {
  const { template, version, instance } = declaration
  const reuse = { template, version, instance, action: 'reuse' as const }
  expect(validDeclaration(declaration)).toBe(true)
  expect(validDeclaration(reuse)).toBe(true)
  expect(validDeclaration({ ...reuse, host: 'other' })).toBe(false)
  expect(validDeclaration({ ...reuse, parameters: { PORT: '6379' } })).toBe(false)
  expect(validDeclaration({ ...declaration, version: '' })).toBe(false)
  expect(validKind({ ...steps[0], kind: 'checkpoint' })).toBe(false)
  expect(
    schedulable({
      id: 'one',
      name: 'Demo',
      revision: 1,
      createdAt: 'now',
      spec: { name: 'Demo', steps },
    }),
  ).toBe(false)
})
it('保存回读按实际值比较普通参数，不能忽略主机或实例变化', () => {
  expect(
    sameDeclaration(declaration, {
      ...declaration,
      parameters: { HOST: '127.0.0.1', PORT: '16379' },
    }),
  ).toBe(true)
  expect(
    sameSteps(
      steps,
      steps.map((s) =>
        s.foundation ? { ...s, foundation: { ...declaration, host: 'other' } } : s,
      ),
    ),
  ).toBe(false)
  expect(sameDeclaration(declaration, { ...declaration, instance: 'another' })).toBe(false)
})
it('改名更新所有直接引用并保持原顺序，重复名称不通过校验', () => {
  const next = rename(steps, 0, 'cache')
  expect(graphOK(next)).toBe(true)
  expect(next.map((s) => s.after)).toEqual([[], ['cache'], ['cache', 'manual']])
  expect(steps[2].after).toEqual(['db', 'manual'])
  expect(graphOK(rename(steps, 0, 'manual'))).toBe(false)
})
