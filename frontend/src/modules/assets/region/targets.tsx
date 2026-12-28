// 区域规则归到哪里：规则里存编号，页面写名称。
import { KindName } from '@/kit'
import type { Kind } from '@/lib/kind'
import type { MasterDataItem, RegionRule, TopologyNode } from '../api'
import { masterPlaces, type Place, topologyPlaces } from '../places'

export interface Targets {
  regions: Place[]
  zones: Place[]
  nodes: Place[]
}

export const ruleTargets = (master?: MasterDataItem[], topology?: TopologyNode[]): Targets => ({
  regions: masterPlaces(master, 'region'),
  zones: masterPlaces(master, 'security_domain'),
  nodes: topologyPlaces(topology),
})

export function TargetNames({ rule, at }: { rule: RegionRule; at: Targets }) {
  const rows: [Kind, string | undefined, Place[]][] = [
    ['region', rule.targetRegion, at.regions],
    ['zone', rule.targetSecurityZone, at.zones],
    ['module', rule.targetTopologyNode, at.nodes],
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
