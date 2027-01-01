import type { FoundationMedia, FoundationPlan, HostAssetView, TargetPlatform } from '@/api/schema'
import { applies } from '@/domain/RepositoryFiles/platform'

export type Platform = TargetPlatform
export const architectures = [
  { value: 'amd64', label: 'x86_64 (amd64)' },
  { value: 'arm64', label: 'ARM64 (aarch64)' },
]
export function hostPlatform(host?: HostAssetView | null): Platform | undefined {
  if (
    !host?.distribution ||
    !host.arch ||
    !host.nodeId ||
    host.nodeDisabled ||
    host.lifecycleStatus === 'retired'
  )
    return
  const arch = host.arch === 'x86_64' ? 'amd64' : host.arch === 'aarch64' ? 'arm64' : host.arch
  if (architectures.some((a) => a.value === arch)) return { distribution: host.distribution, arch }
}

export function overlaps(items: FoundationMedia[] | undefined, draft: Platform) {
  return !!items?.some((m) => applies(m, draft, true))
}

export function forHost(plan: FoundationPlan, platform: Platform | undefined) {
  if (!platform) return
  const matched = plan.media?.filter((m) => applies(m, platform, false))
  if (matched?.length === 1) return matched[0]
}
