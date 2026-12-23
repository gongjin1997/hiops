import { formatNumber } from '@/lib/format'
import type { ProductVersionListItem } from '../api'
import L from '../versionDeployment.json'
import { StatusDot } from '@/kit'

// 仅用于环境列表。部署数和在途证据可以分别缺省，不从版本详情或其他台账推算。
type EnvironmentVersion = ProductVersionListItem & {
  deployment?: { deployedServiceCount?: number; deploying?: boolean }
}

export function VersionDeployment({
  row,
  env,
  total,
}: {
  row: EnvironmentVersion
  env: string
  total?: number
}) {
  const data = row.deployment
  if (
    !data ||
    typeof data !== 'object' ||
    Array.isArray(data) ||
    (row.envId && row.envId !== env) ||
    (row.scope === 'env_local' && row.envId !== env)
  ) {
    return <span>{L.unknown}</span>
  }
  const { deploying, deployedServiceCount: count } = data
  if (deploying === true) return <StatusDot tone="processing">{L.active}</StatusDot>
  if (
    (deploying !== undefined && deploying !== false) ||
    total === undefined ||
    typeof count !== 'number' ||
    !Number.isSafeInteger(count) ||
    count < 0 ||
    count > total
  ) {
    return <span>{L.unknown}</span>
  }
  // 现网为零时仍可能在部署，只有明确未在途才能显示“未部署”。
  if (count === 0)
    return deploying === false ? (
      <StatusDot tone="neutral">{L.none}</StatusDot>
    ) : (
      <span>{L.unknown}</span>
    )
  return (
    <span className="tabular-nums">
      {L.count.replace('{deployed}', formatNumber(count)).replace('{total}', formatNumber(total))}
    </span>
  )
}
