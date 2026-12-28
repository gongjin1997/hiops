import { describe, expect, it } from 'vitest'
import { hostOf, nodeOf, placeOf } from '@/testing/hosts'
import { ALL, assetTree, levelName, UNASSIGNED } from '../assetTree'

const tree = [
  nodeOf('c', 'cluster', '东区', 'a'),
  nodeOf('b', 'business', '第二业务'),
  nodeOf('a', 'business', '交易'),
  nodeOf('m', 'module', '记账', 'c'),
  nodeOf('d', 'cluster', '西区', 'a'),
]
const resource = [
  placeOf('z', 'security_domain', '内网', 'r'),
  placeOf('r', 'region', '华东', 't'),
  placeOf('t', 'enterprise', '总公司'),
]
const ids = (rows: { key: string }[]) => rows.map((n) => n.key)

describe('assetTree', () => {
  it('子在父前也接得上，同级保持接口顺序', () => {
    const { root, byKey } = assetTree('business', tree, [], [])
    expect(ids(root.children)).toEqual([UNASSIGNED, 'b', 'a'])
    expect(ids(byKey.get('a')!.children)).toEqual(['c', 'd'])
    expect(byKey.get('m')?.parent?.key).toBe('c')
    expect(levelName(byKey.get('m')!)).toBe('模块')
    expect(byKey.get('m')?.kind).toBe('module')
  })

  it('主机算进所在节点和每一级上级；没归类的单独算', () => {
    const { byKey } = assetTree(
      'business',
      tree,
      [],
      [
        hostOf('x', { topologyNodeId: 'm', lifecycleStatus: 'retired' }),
        hostOf('y', { topologyNodeId: 'm' }),
        hostOf('z', { topologyNodeId: 'a' }),
        hostOf('free'),
      ],
    )
    expect(['a', 'b', 'c', 'm', 'd', ALL].map((k) => byKey.get(k)!.count)).toEqual([
      3, 0, 2, 2, 0, 4,
    ])
    expect([...byKey.get(UNASSIGNED)!.hostIds]).toEqual(['free'])
  })

  it('资源分组归在安全域，只定了区域的归在区域', () => {
    const { byKey } = assetTree('resource', [], resource, [
      hostOf('x', { securityZoneId: 'z', regionId: 'r' }),
      hostOf('y', { regionId: 'r' }),
      hostOf('free', { topologyNodeId: 'm' }),
    ])
    expect(['z', 'r', 't'].map((k) => byKey.get(k)!.count)).toEqual([1, 2, 2])
    expect([...byKey.get(UNASSIGNED)!.hostIds]).toEqual(['free'])
    expect(levelName(byKey.get('z')!)).toBe('安全域')
  })

  it('树比主机先读到旧的：主机指向还没出现的节点时先算在未归入', () => {
    const { byKey } = assetTree('business', tree, [], [hostOf('x', { topologyNodeId: 'new' })])
    expect([...byKey.get(UNASSIGNED)!.hostIds]).toEqual(['x'])
  })
})
