import { describe, expect, it } from 'vitest'
import { ALL, assetTree, UNASSIGNED } from '../assetTree'
import type { Host, MasterDataItem, TopologyNode } from '../api'

const host = (id: string, extra: Partial<Host> = {}): Host => ({
  id,
  hostName: id,
  address: '192.0.2.1',
  revision: 1,
  channelType: 'none',
  lifecycleStatus: 'planned',
  goNodeOnline: false,
  ...extra,
})
const tree: TopologyNode[] = [
  { id: 'c', name: '东区', parentId: 'a' },
  { id: 'b', name: '第二业务' },
  { id: 'a', name: '交易', hostIds: ['one', 'gone'] },
  { id: 'm', name: '记账', parentId: 'c', hostIds: ['one', 'two'] },
  { id: 'd', name: '西区', parentId: 'a' },
]
const ledger = [
  host('retired', { topologyNode: '记账', lifecycleStatus: 'retired' }),
  host('two'),
  host('free'),
  host('one', { businessGroup: '记账' }),
]
const resource: MasterDataItem[] = [
  {
    id: 'zone',
    sourceId: 'z',
    sourceName: '内网',
    sourceType: 'security_area',
    sourceParentId: 'region',
  },
  { id: 'region', sourceId: 'r', sourceName: '华东', sourceType: 'region', parentId: 'a' },
  { id: 'a', sourceName: '账号层', sourceType: 'account', sourceParentId: 't' },
  {
    id: 'tenant',
    sourceId: 't',
    sourceName: '总公司',
    sourceType: 'company',
    sourceParentId: 'default',
  },
]

describe('assetTree', () => {
  it('子在父前仍按真实关联连接，同级保持接口顺序', () => {
    const model = assetTree('business', tree, [], ledger)
    expect(model.root.children.map((n) => n.key)).toEqual([UNASSIGNED, 'biz:b', 'biz:a'])
    expect(model.byKey.get('biz:a')?.children.map((n) => n.key)).toEqual(['biz:c', 'biz:d'])
    expect(model.byKey.get('biz:m')?.parent).toBe('biz:c')
  })

  it('父级汇总按主机 ID 去重，忽略不存在的主机，主机台账仍按原序', () => {
    const { byKey } = assetTree('business', tree, [], ledger)
    expect(byKey.get(ALL)?.count).toBe(4)
    expect(byKey.get('biz:c')?.count).toBe(3)
    expect(byKey.get('biz:a')?.count).toBe(3)
    expect(ledger.filter((h) => byKey.get('biz:a')?.hostIds.has(h.id)).map((h) => h.id)).toEqual([
      'retired',
      'two',
      'one',
    ])
    expect([...byKey.get(UNASSIGNED)!.hostIds]).toEqual(['free'])
  })

  it('内嵌 child 的 instId 与外层记录分开，不会变为可写实体', () => {
    const legacy = [
      {
        id: 'old',
        name: '旧业务',
        instId: 'old-root',
        child: [
          { name: '旧集群', instId: 's', child: [{ name: '模块', instId: 'm', hostIds: ['two'] }] },
        ],
      },
    ]
    const { nodes } = assetTree('business', legacy, [], ledger)
    expect(nodes.map((n) => n.label)).toEqual(['旧业务', '旧集群', '模块'])
    expect(nodes[2].business).toBeUndefined()
    expect(nodes[2].parent).toBe(nodes[1].key)
    expect(nodes[0].count).toBe(1)
  })

  it('旧节点缺名、重复或缺少 ID 时仍能逐个定位', () => {
    const { nodes } = assetTree(
      'business',
      [
        { id: 'old/a', name: '', child: [{ instId: 'c' }, { instId: 'c' }, { objName: '旧' }] },
        { id: 'old', name: '副本', child: [{ instId: 'c' }] },
      ],
      [],
      [],
    )
    expect(new Set(nodes.map((n) => n.key)).size).toBe(6)
    expect(nodes[3].label).toBe('旧')
    expect(nodes[0].label).toBe('old/a')
  })

  it('循环、缺父、自引用单列，正常下级不丢失', () => {
    const t = assetTree(
      'business',
      [
        { id: 'a', name: 'A', parentId: 'b' },
        { id: 'b', name: 'B', parentId: 'a' },
        { id: 'c', name: 'C', parentId: 'a' },
        { id: 'd', name: 'D', parentId: 'd' },
        { id: 'e', name: 'E', parentId: 'missing' },
      ],
      [],
      [],
    )
    expect(t.root.children.map((n) => n.label)).toEqual(['未归入', 'A', 'B', 'D', 'E'])
    expect(t.nodes.filter((n) => n.unresolved)).toHaveLength(4)
    expect(t.nodes[0].children[0].key).toBe('biz:c')
  })

  it('仅同名不能推断宿主，明确 hostIds 仍可定位', () => {
    const t = assetTree(
      'business',
      [
        { id: 'a', name: 'A' },
        { id: 'b', name: 'A', hostIds: ['x'] },
      ],
      [],
      [host('x'), host('y', { businessGroup: 'A' })],
    )
    expect(t.ambiguous).toBe(true)
    expect(t.nodes.map((n) => n.count)).toEqual([0, 1])
    expect([...t.byKey.get(UNASSIGNED)!.hostIds]).toEqual(['y'])
  })

  it('真实四层资源树，按 sourceId 兼容 id，安全域归并至企业', () => {
    const t = assetTree('resource', [], resource, [
      host('x', { securityZoneId: 'z', enterpriseId: 't' }),
      host('y', { regionId: 'region' }),
      host('z', { securityZoneName: '内网' }),
      host('free'),
    ])
    expect(t.nodes.map((n) => n.count)).toEqual([2, 3, 3, 3])
    expect(t.nodes.map((n) => n.parent)).toEqual(['res:region', 'res:a', 'res:tenant', undefined])
    expect([...t.byKey.get(UNASSIGNED)!.hostIds]).toEqual(['free'])
    expect(t.unresolved).toBe(false)
  })

  it('资源按类别匹配，名称不覆盖明确的其他编号', () => {
    const t = assetTree(
      'resource',
      [],
      [
        { id: 'a', sourceName: '同名', sourceType: 'region' },
        { id: 'b', sourceName: '同名', sourceType: 'security_zone' },
      ],
      [host('x', { regionName: '同名' }), host('y', { regionId: 'else', regionName: '同名' })],
    )
    expect(t.nodes.map((n) => n.count)).toEqual([1, 0])
  })

  it('满一页不等于缺失节点可以当作未归入', () => {
    const records = Array.from({ length: 200 }, (_, n) => ({
      id: String(n),
      name: '模块' + n,
      level: 'module',
    }))
    const t = assetTree(
      'business',
      records,
      [],
      [host('named', { businessGroup: '未返回' }), host('no-group')],
    )
    expect([...t.byKey.get(UNASSIGNED)!.hostIds]).toEqual(['no-group'])
    expect(t.root.children).toHaveLength(201)
    expect(t.nodes.every((x) => !x.parent)).toBe(true)
  })
  it('保留台账上限 9999 条的原始顺序，首尾同名归属不按主机名去重', () => {
    const list = Array.from({ length: 9999 }, (_, i) =>
      host(String(9999 - i), { businessGroup: '记账', hostName: '重复名称' }),
    )
    const t = assetTree('business', tree, [], list)
    expect(t.byKey.get('biz:a')?.count).toBe(9999)
    const matches = list.filter((h) => t.byKey.get('biz:a')!.hostIds.has(h.id))
    expect(matches[0].id).toBe('9999')
    expect(matches.at(-1)?.id).toBe('1')
  })
})
