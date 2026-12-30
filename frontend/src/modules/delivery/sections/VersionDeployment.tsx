import { formatNumber } from '@/lib/format'
import type { ProductVersionListItem } from '../api'
import L from '../versionDeployment.json'
import { StatusDot } from '@/kit'

// 仅用于环境列表。部署数和在途证据可以分别缺省，不从版本详情或其他台账推算。
type EnvironmentVersion = ProductVersionListItem & {
  deployment?: { deployedServiceCount?: number; deploying?: boolean }
}

export function VersionDeployment({ row }: { row: EnvironmentVersion }) {
  const { deployment: data, serviceCount: total } = row
  if (!data || typeof data !== 'object' || Array.isArray(data)) return <span>{L.unknown}</span>
  const { deploying, deployedServiceCount: count } = data
  if (deploying === true) return <StatusDot tone="processing">{L.active}</StatusDot>
  if (
    (deploying !== undefined && deploying !== false) ||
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
    <StatusDot tone={count === total ? 'success' : 'warning'}>
      {count === total
        ? L.all
        : L.count
            .replace('{deployed}', formatNumber(count))
            .replace('{total}', formatNumber(total))}
    </StatusDot>
  )
}
