// 概览：配置、归属、hiops-agent、磁盘和网卡。IP、生命周期、接入状态已在左栏，这里不重复。
import { msg } from '@/i18n'
import {
  DescriptionList,
  Digits,
  Hint,
  KindName,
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
import { AgentPanel } from './AgentPanel'

const O = msg.assets.hostDetail.overview

/** 统计格里数字和单位分开写。 */
function size(bytes?: number) {
  const [value, unit] = formatMemoryBytes(bytes).split(' ')
  return { value: value || msg.common.empty, unit }
}
const P = msg.assets.places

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
  const labels = Object.entries(host.labels).sort(([a], [b]) => a.localeCompare(b))
  const disks = host.disks ?? []
  const total = disks.reduce((n, d) => n + d.totalBytes, 0)
  const free = disks.reduce((n, d) => n + d.freeBytes, 0)
  // 归属是谁定的：人工定的不会被区域规则改掉，要让人看得出来
  const placedBy = (manual: boolean) =>
    manual ? O.manual : host.ruleName && O.byRule(host.ruleName)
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
      {host.cpu ? (
        <StatRow bare>
          <StatTile label={O.cpu} value={host.cpu} unit={O.coreUnit} sub={host.arch} />
          <StatTile label={O.memory} {...size(host.memoryBytes)} />
          <StatTile
            label={O.disk}
            {...size(total || host.diskBytes)}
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
            label: P.node,
            value: host.topologyNodeId && (
              <KindName
                kind={nodeKind}
                to={envHref(env, `assets/topology?node=${encodeURIComponent(host.topologyNodeId)}`)}
              >
                {host.topologyNodeName}
              </KindName>
            ),
            hint: host.topologyNodeId && placedBy(host.topologyManual),
          },
          {
            label: P.region,
            value: host.regionName && <KindName kind="region">{host.regionName}</KindName>,
            hint: host.regionId && placedBy(host.locationManual),
          },
          {
            label: P.zone,
            value: host.securityZoneName && (
              <KindName kind="zone">{host.securityZoneName}</KindName>
            ),
            hint: host.securityZoneId && placedBy(host.locationManual),
          },
          { label: O.os, value: host.osInfo },
          {
            label: O.labels,
            span: 2,
            value: labels.length > 0 && (
              <span className="flex flex-wrap gap-1">
                {labels.map(([k, v]) => (
                  <Tag key={k}>
                    {k}={v}
                  </Tag>
                ))}
              </span>
            ),
          },
          host.description ? { label: O.description, value: host.description, span: 'all' } : false,
        ]}
      />

      <AgentPanel env={env} host={host} />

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
                    <Digits key={a}>{a}</Digits>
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
