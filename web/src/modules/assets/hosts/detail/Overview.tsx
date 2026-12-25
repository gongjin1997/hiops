// 概览：配置、归属、执行通道、磁盘和网卡。IP、生命周期、通道标签已在左栏，这里不重复。
import { msg } from '@/i18n'
import {
  DescriptionList,
  Hint,
  KindName,
  Mono,
  Notice,
  PaneSection,
  SectionTitle,
  StatRow,
  StatTile,
  Tag,
  Time,
  UsageBar,
} from '@/kit'
import type { Kind } from '@/lib/kind'
import { envHref } from '@/lib/env'
import type { Host } from '../../api'
import { formatMemoryBytes } from '../../util'
import { ChannelTable } from './Channels'

const O = msg.assets.hostDetail.overview

/** 这个字段是谁写的：手工填的不会被规则和采集覆盖，要让人看得出来。 */
function sourceOf(host: Host, ...keys: string[]): string | undefined {
  for (const key of keys) {
    const entry = host.fieldSources?.[key] as { source?: string } | undefined
    if (entry?.source) return O.sources[entry.source]
  }
}

export function Overview({
  env,
  host,
  nodeKind,
}: {
  env: string
  host: Host
  /** 业务节点是业务、集群还是模块 */
  nodeKind: Kind
}) {
  const labels = Object.entries(host.labels ?? {}).sort(([a], [b]) => a.localeCompare(b))
  const disks = host.disks ?? []
  const total = disks.reduce((n, d) => n + d.totalBytes, 0)
  const free = disks.reduce((n, d) => n + d.freeBytes, 0)
  const measured = !!(host.cpu || host.memoryBytes || total || host.diskBytes)
  return (
    <PaneSection>
      {host.lifecycleStatus === 'retired' && (
        <Notice type="warning" title={msg.assets.hosts.retiredNote}>
          {host.retiredAt && (
            <>
              <Time value={host.retiredAt} />
              {host.retireReason && ` · ${host.retireReason}`}
            </>
          )}
        </Notice>
      )}
      {measured ? (
        <StatRow>
          <StatTile
            label={O.cpu}
            value={host.cpu || msg.common.empty}
            unit={O.coreUnit}
            sub={host.arch}
          />
          <StatTile
            label={O.memory}
            value={formatMemoryBytes(host.memoryBytes) || msg.common.empty}
          />
          <StatTile
            label={O.disk}
            value={formatMemoryBytes(total || host.diskBytes) || msg.common.empty}
            sub={total > 0 && O.diskFree(formatMemoryBytes(free))}
          />
        </StatRow>
      ) : (
        <Hint>{O.unmeasured}</Hint>
      )}

      <SectionTitle>{O.basic}</SectionTitle>
      <DescriptionList
        columns={3}
        items={[
          {
            label: O.node,
            value: host.topologyNodeId ? (
              <KindName
                kind={nodeKind}
                to={envHref(env, `assets/topology?node=${encodeURIComponent(host.topologyNodeId)}`)}
              >
                {host.topologyNodeName || host.businessGroup}
              </KindName>
            ) : (
              host.businessGroup
            ),
            hint:
              !host.topologyNodeId && host.businessGroup
                ? msg.assets.hosts.looseNode
                : sourceOf(host, 'topology_node'),
          },
          {
            label: O.region,
            value: host.regionName && <KindName kind="region">{host.regionName}</KindName>,
            hint: sourceOf(host, 'region_code', 'region_name'),
          },
          {
            label: O.zone,
            value: host.securityZoneName && (
              <KindName kind="zone">{host.securityZoneName}</KindName>
            ),
            hint: sourceOf(host, 'security_area', 'group_name'),
          },
          { label: O.os, value: host.osInfo },
          {
            label: O.labels,
            span: 2,
            value: labels.length > 0 && (
              <span className="flex flex-wrap gap-1">
                {labels.map(([k, v]) => (
                  <Tag key={k}>
                    {k}={String(v)}
                  </Tag>
                ))}
              </span>
            ),
          },
          host.description ? { label: O.description, value: host.description, span: 'all' } : false,
        ]}
      />

      <SectionTitle>{O.channels}</SectionTitle>
      <ChannelTable env={env} host={host} />

      {disks.length > 0 && (
        <>
          <SectionTitle>{O.disks}</SectionTitle>
          <div className="grid gap-x-8 gap-y-4 md:grid-cols-2">
            {disks.map((d) => (
              <UsageBar
                key={d.mountPoint}
                label={d.mountPoint}
                used={d.totalBytes - d.freeBytes}
                total={d.totalBytes}
              >
                {O.diskUsed(
                  Math.round(((d.totalBytes - d.freeBytes) / (d.totalBytes || 1)) * 100),
                  formatMemoryBytes(d.freeBytes) || '0',
                )}
              </UsageBar>
            ))}
          </div>
        </>
      )}
      {(host.interfaces?.length ?? 0) > 0 && (
        <>
          <SectionTitle>{O.interfaces}</SectionTitle>
          <DescriptionList
            columns={3}
            items={host.interfaces!.map((i) => ({
              key: i.name,
              label: i.name,
              value: i.addresses?.length ? (
                <span className="flex flex-col">
                  {i.addresses.map((a) => (
                    <Mono key={a}>{a}</Mono>
                  ))}
                </span>
              ) : (
                <Hint>{O.noAddress}</Hint>
              ),
            }))}
          />
        </>
      )}
    </PaneSection>
  )
}
