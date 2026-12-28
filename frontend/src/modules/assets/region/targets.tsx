// 区域规则归到哪里：规则里存编号，页面写名称。
import { KindName } from '@/kit'
import type { Kind } from '@/lib/kind'
import type { MasterDataItem } from '@/api/schema'
import type { RegionRule, TopologyNode } from '../api'
import { masterPlaces, type Place, topologyPlaces, topologyValue } from '../places'

export interface Targets {
  regions: Place[]
  zones: Place[]
  nodes: Place[]
  topology?: TopologyNode[]
}

export const ruleTargets = (master?: MasterDataItem[], topology?: TopologyNode[]): Targets => ({
  regions: masterPlaces(master, 'region'),
  zones: masterPlaces(master, 'security_domain'),
  nodes: topologyPlaces(topology),
  topology,
})

/** 业务节点存的是名称时，能对上的换成编号，对不上的原样留着。 */
export const targetValues = (rule: RegionRule | undefined, at: Targets) => ({
  targetRegion: rule?.targetRegion,
  targetSecurityZone: rule?.targetSecurityZone,
  targetTopologyNode: topologyValue(at.topology, rule?.targetTopologyNode),
})

export function TargetNames({ rule, at }: { rule: RegionRule; at: Targets }) {
  const values = targetValues(rule, at)
  const rows: [Kind, string | undefined, Place[]][] = [
    ['region', values.targetRegion, at.regions],
    ['zone', values.targetSecurityZone, at.zones],
    ['module', values.targetTopologyNode, at.nodes],
  ]
  return (
    <span className="flex min-w-0 flex-wrap gap-x-3 gap-y-1 whitespace-normal py-1">
      {rows.map(([kind, value, places]) => {
        if (!value) return null
        const name = places.find((p) => p.value === value)?.label ?? value
        return (
          <KindName key={kind} kind={kind}>
            {name}
          </KindName>
        )
      })}
    </span>
  )
}
