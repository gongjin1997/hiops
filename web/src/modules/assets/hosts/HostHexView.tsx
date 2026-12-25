// 主机的蜂窝视图（DESIGN.md「蜂窝图」）：一格一台，按模块、区域、安全域或执行通道分组。
import { useMemo, useState } from 'react'
import { HexGrid, HexLegend, hexSizeFor } from '@/domain/Hex/HexGrid'
import { msg } from '@/i18n'
import { Select, Switch } from '@/kit'
import { labels, summarize, type useHealth } from '@/lib/overview/health'
import { labelOf } from '@/lib/status'
import s from '../assets.module.css'
import type { Host } from '../api'

const H = msg.assets.hosts
type GroupBy = 'module' | 'region' | 'zone' | 'channel'

const groupName: Record<GroupBy, (h: Host) => string> = {
  module: (h) => h.topologyNodeName || h.businessGroup || H.noGroup,
  region: (h) => h.regionName || H.noGroup,
  zone: (h) => h.securityZoneName || H.noGroup,
  channel: (h) => labelOf(msg.assets.channel, h.channelType, 'assets.channel'),
}

export function HostHexView({
  hosts,
  classify,
  onOpen,
}: {
  hosts: Host[]
  classify: ReturnType<typeof useHealth>['classify']
  onOpen: (id: string) => void
}) {
  const [groupBy, setGroupBy] = useState<GroupBy>('module')
  const [onlyBad, setOnlyBad] = useState(false)
  const [badFirst, setBadFirst] = useState(true)
  const [hidden, setHidden] = useState<string[]>([])
  const data = useMemo(
    () => summarize(hosts, classify, groupName[groupBy]),
    [hosts, classify, groupBy],
  )
  return (
    <div className={s.hexBody}>
      <div className="flex flex-wrap items-center gap-x-5 gap-y-2">
        <Select
          size="sm"
          className="w-32"
          aria-label={H.group}
          value={groupBy}
          onChange={(v) => setGroupBy(v as GroupBy)}
          options={Object.entries(H.groupBy).map(([value, label]) => ({ value, label }))}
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
