import { describe, expect, it } from 'vitest'
import { regionPlaces, zonePlaces, topologyPlaces } from '../places'
import type { MasterDataItem } from '@/api/schema'
import { ALL, assetTree, levelName, UNASSIGNED } from '../assetTree'
import type { Host, TopologyNode } from '../api'

const host = (id: string, extra: Partial<Host> = {}): Host => ({
  id,
  hostName: id,
  address: '192.0.2.1',
  revision: 1,
  labels: {},
  topologyManual: false,
  locationManual: false,
  lifecycleStatus: 'planned',
  nodeOnline: false,
  ...extra,
})
const base = {
  updatedBy: 'test',
  updatedAt: '2026-01-01T00:00:00Z',
  level: 'business' as const,
  parentId: '',
  description: '',
}
const tree: TopologyNode[] = [
  { ...base, id: 'c', name: '东区', parentId: 'a' },
  { ...base, id: 'b', name: '第二业务' },
  { ...base, id: 'a', name: '交易' },
  { ...base, id: 'm', name: '记账', parentId: 'c' },
  { ...base, id: 'd', name: '西区', parentId: 'a' },
]
const ledger = [
  host('retired', { topologyNodeId: 'm', lifecycleStatus: 'retired' }),
  host('two', { topologyNodeId: 'm' }),
  host('free'),
  host('one', { topologyNodeId: 'm', topologyNodeName: '记账' }),
]
const masterBase = {
  parentId: '',
  code: '',
  description: '',
  hostCount: 0,
  ruleCount: 0,
  groupCount: 0,
  updatedBy: 'test',
  updatedAt: '2026-01-01T00:00:00Z',
}
const resource: MasterDataItem[] = [
  { ...masterBase, id: 'z', name: '内网', parentId: 'r', level: 'security_domain' },
  {
    ...masterBase,
    id: 'r',
    name: '华东',
    parentId: 't',
    level: 'region',
  },
  { ...masterBase, id: 't', name: '企业甲', level: 'enterprise' },
]

describe('assetTree', () => {
  it('子在父前仍按真实关联连接，同级保持接口顺序', () => {
    const model = assetTree('business', tree, [], ledger)
    expect(model.root.children.map((n) => n.key)).toEqual([UNASSIGNED, 'b', 'a'])
    expect(model.byKey.get('a')?.children.map((n) => n.key)).toEqual(['c', 'd'])
    expect(model.byKey.get('m')?.parent?.key).toBe('c')
  })

  it('父级只汇总台账中的实际归属，主机顺序保持不变', () => {
    const { byKey } = assetTree('business', tree, [], ledger)
    expect(byKey.get(ALL)?.count).toBe(4)
    expect(byKey.get('c')?.count).toBe(3)
    expect(byKey.get('a')?.count).toBe(3)
    expect(ledger.filter((h) => byKey.get('a')?.hostIds.has(h.id)).map((h) => h.id)).toEqual([
      'retired',
      'two',
      'one',
    ])
    expect([...byKey.get(UNASSIGNED)!.hostIds]).toEqual(['free'])
  })

  it('循环、缺父、自引用单列，正常下级不丢失', () => {
    const t = assetTree(
      'business',
      [
        { ...base, id: 'a', name: 'A', parentId: 'b' },
        { ...base, id: 'b', name: 'B', parentId: 'a' },
        { ...base, id: 'c', name: 'C', parentId: 'a' },
        { ...base, id: 'd', name: 'D', parentId: 'd' },
        { ...base, id: 'e', name: 'E', parentId: 'missing' },
      ],
      [],
      [],
    )
    expect(t.root.children.map((n) => n.label)).toEqual(['未归入', 'A', 'B', 'D', 'E'])
    expect(t.nodes.filter((n) => n.unresolved)).toHaveLength(4)
    expect(t.nodes[0].children[0].key).toBe('c')
    expect(topologyPlaces(t.nodes.map((n) => n.business!)).map((p) => p.label)).toEqual([
      'A',
      'B',
      'A / C',
      'D',
      'E',
    ])
  })

  it('两个节点同名时按编号归入，不影响未分组主机', () => {
    const t = assetTree(
      'business',
      [
        { ...base, id: 'a', name: 'A' },
        { ...base, id: 'b', name: 'A' },
      ],
      [],
      [host('x', { topologyNodeId: 'b' }), host('y', {})],
    )
    expect(t.nodes.map((n) => n.count)).toEqual([0, 1])
    expect([...t.byKey.get(UNASSIGNED)!.hostIds]).toEqual(['y'])
  })

  it('资源树按安全域、区域和企业编号向上汇总，同一台主机只统计一次', () => {
    const t = assetTree('resource', [], resource, [
      host('x', { securityZoneId: 'z' }),
      host('y', { regionId: 'r' }),
      host('z', { securityZoneId: 'z', regionId: 'r' }),
      host('free'),
    ])
    expect(t.nodes.map((n) => n.count)).toEqual([2, 3, 3])
    expect(t.nodes.map((n) => n.parent?.key)).toEqual(['r', 't', undefined])
    expect([...t.byKey.get(UNASSIGNED)!.hostIds]).toEqual(['free'])
    expect(t.unresolved).toBe(false)
  })

  it('同名区域只按编号匹配，不能按名称猜归属', () => {
    const t = assetTree(
      'resource',
      [],
      [
        { ...masterBase, id: 'a', name: '同名', level: 'region' },
        { ...masterBase, id: 'b', name: '同名', level: 'region' },
      ],
      [
        host('x', { regionId: 'a', regionName: '同名' }),
        host('y', { regionId: 'else', regionName: '同名' }),
        host('z', { regionName: '同名' }),
      ],
    )
    expect(t.nodes.map((n) => n.count)).toEqual([1, 0])
  })

  it('编号指向没有返回的节点时，不当作未归入，也不算进别的节点', () => {
    const t = assetTree(
      'business',
      tree,
      [],
      [host('lost', { topologyNodeId: 'missing' }), host('free')],
    )
    expect([...t.byKey.get(UNASSIGNED)!.hostIds]).toEqual(['free'])
    expect(t.byKey.get(ALL)?.count).toBe(2)
    expect(t.nodes.every((n) => n.count === 0)).toBe(true)
  })

  it('业务、模块和集群各自显示名称和图标', () => {
    const { nodes } = assetTree(
      'business',
      [
        { ...base, id: 'r', name: '交易', level: 'business' },
        { ...base, id: 'm', name: '记账', level: 'module' },
        { ...base, id: 'x', name: '其他', level: 'cluster' },
      ],
      [],
      [],
    )
    expect(nodes.map((n) => [levelName(n), n.kind])).toEqual([
      ['业务', 'business'],
      ['模块', 'module'],
      ['集群', 'set'],
    ])
  })

  it('主机很多时保留台账的原始顺序，同名主机不合并', () => {
    const list = Array.from({ length: 9999 }, (_, i) =>
      host(String(9999 - i), { topologyNodeId: 'm', hostName: '重复名称' }),
    )
    const t = assetTree('business', tree, [], list)
    expect(t.byKey.get('a')?.count).toBe(9999)
    const matches = list.filter((h) => t.byKey.get('a')!.hostIds.has(h.id))
    expect(matches[0].id).toBe('9999')
    expect(matches.at(-1)?.id).toBe('1')
  })
})

it('同名区域和安全域显示各自上级，提交值仍用编号', () => {
  const rows: MasterDataItem[] = [
    ...resource,
    { ...masterBase, id: 'b', level: 'enterprise', name: '企业乙' },
    { ...masterBase, id: 'r2', parentId: 'b', level: 'region', name: '华东' },
    { ...masterBase, id: 'z2', parentId: 'r2', level: 'security_domain', name: '内网' },
  ]
  expect(regionPlaces(rows)).toEqual([
    { value: 'r', label: '企业甲 / 华东' },
    { value: 'r2', label: '企业乙 / 华东' },
  ])
  expect(zonePlaces(rows)).toEqual([
    { value: 'z', label: '企业甲 / 华东 / 内网' },
    { value: 'z2', label: '企业乙 / 华东 / 内网' },
  ])
})
