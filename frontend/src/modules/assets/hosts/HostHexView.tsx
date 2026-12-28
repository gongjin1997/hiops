// 主机的蜂窝视图（DESIGN.md「蜂窝图」）：一格一台，按业务节点、区域、安全域或接入状态分组。
import { useMemo, useState } from 'react'
import { HexGrid, HexLegend, hexSizeFor } from '@/domain/Hex/HexGrid'
import { msg } from '@/i18n'
import { Select, Switch } from '@/kit'
import { labels, summarize, type useHealth } from '@/lib/overview/health'
import { labelOptions } from '@/lib/status'
import s from '../assets.module.css'
import type { Host, TopologyNode } from '../api'
import { topologyPlaces } from '../places'

const H = msg.assets.hosts
type GroupBy = keyof typeof H.groupBy

const none = H.unassigned

/** 主机算在哪一组，写组的名称。业务节点写全路径：不同业务里常有同名的模块。 */
function groupName(by: GroupBy, h: Host, paths: Map<string, string>): string {
  if (by === 'node') return paths.get(h.topologyNodeId ?? '') ?? none
  if (by === 'region') return h.regionName || none
  if (by === 'zone') return h.securityZoneId ? `${h.regionName} / ${h.securityZoneName}` : none
  return msg.assets.access[h.nodeId ? 'connected' : 'none']
}

export function HostHexView({
  hosts,
  topology,
  classify,
  onOpen,
}: {
  hosts: Host[]
  topology: TopologyNode[] | undefined
  classify: ReturnType<typeof useHealth>['classify']
  onOpen: (id: string) => void
}) {
  const [groupBy, setGroupBy] = useState<GroupBy>('node')
  const [onlyBad, setOnlyBad] = useState(false)
  const [badFirst, setBadFirst] = useState(true)
  const [hidden, setHidden] = useState<string[]>([])
  const data = useMemo(() => {
    const paths = new Map(topologyPlaces(topology).map((p) => [p.value, p.label]))
    return summarize(hosts, classify, (h) => groupName(groupBy, h, paths))
  }, [hosts, topology, classify, groupBy])
  return (
    <div className={s.hexBody}>
      <div className="flex flex-wrap items-center gap-x-5 gap-y-2">
        <Select
          size="sm"
          className="w-36"
          aria-label={H.group}
          value={groupBy}
          onChange={(v) => setGroupBy(v as GroupBy)}
          options={labelOptions(H.groupBy)}
        />
        <label className="flex items-center gap-2 text-13 text-muted-foreground">
          {H.badFirst}
          <Switch size="sm" checked={badFirst} onChange={setBadFirst} />
        </label>
        <label className="flex items-center gap-2 text-13 text-muted-foreground">
          {H.onlyBad}
          <Switch size="sm" checked={onlyBad} onChange={setOnlyBad} />
        </label>
      </div>
      <HexLegend
        mode="node"
        counts={data.counts}
        hidden={hidden}
        onToggle={(st) =>
          setHidden((p) => (p.includes(st) ? p.filter((x) => x !== st) : [...p, st]))
        }
        labels={labels}
      />
      <HexGrid
        mode="node"
        layoutKey={groupBy}
        groups={data.groups}
        labels={labels}
        hidden={hidden}
        onlyBad={onlyBad}
        badFirst={badFirst}
        size={hexSizeFor(hosts.length)}
        unit={H.unit}
        badLabel={H.hexBad}
        warnLabel={H.hexWarn}
        ariaLabel={H.hexAria}
        onOpen={(it) => onOpen(it.id)}
      />
    </div>
  )
}
