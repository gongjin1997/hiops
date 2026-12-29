import { expect, it } from 'vitest'
import { hasDependencyCycle } from '../dependencies'

it('同一条依赖可被多步引用，未知节点由调用方单独校验', () => {
  const nodes = [
    { key: 'a', after: [] },
    { key: 'b', after: ['a'] },
    { key: 'c', after: ['a', 'b', 'missing'] },
  ]
  expect(hasDependencyCycle(nodes, (s) => s.after)).toBe(false)
  nodes[0].after = ['c']
  expect(hasDependencyCycle(nodes, (s) => s.after)).toBe(true)
})

it('检查自引用、不连通的环和没有前置步骤的成员', () => {
  const cycle = (refs: (string[] | undefined)[]) =>
    hasDependencyCycle(
      refs.map((dependsOn, i) => ({ key: String(i), dependsOn })),
      (s) => s.dependsOn,
    )
  expect(cycle([])).toBe(false)
  expect(cycle([undefined, ['0'], ['1']])).toBe(false)
  expect(cycle([['0']])).toBe(true)
  expect(cycle([undefined, ['2'], ['1']])).toBe(true)
})

it('checks a long dependency chain without using the call stack', () => {
  const nodes = Array.from({ length: 20000 }, (_, i) => ({
    key: String(i),
    dependsOn: i === 19999 ? [] : [String(i + 1)],
  }))
  expect(hasDependencyCycle(nodes, (s) => s.dependsOn)).toBe(false)
  nodes.at(-1)!.dependsOn = ['0']
  expect(hasDependencyCycle(nodes, (s) => s.dependsOn)).toBe(true)
})
