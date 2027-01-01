import { formatNumber } from '@/lib/format'
import type { ProductVersionListItem } from '../api'
import L from '../versionDeployment.json'
import { StatusDot } from '@/kit'

export function VersionDeployment({ row }: { row: ProductVersionListItem }) {
  const { deployment: data, serviceCount: total } = row
  if (!data || typeof data !== 'object' || Array.isArray(data)) return <span>{L.unknown}</span>
  const { deploying, deployedServiceCount: count } = data
  if (
    (deploying !== undefined && typeof deploying !== 'boolean') ||
    typeof count !== 'number' ||
    !Number.isSafeInteger(count) ||
    count < 0 ||
    count > total
  ) {
    return <span>{L.unknown}</span>
  }
  if (deploying) return <StatusDot tone="processing">{L.active}</StatusDot>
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
