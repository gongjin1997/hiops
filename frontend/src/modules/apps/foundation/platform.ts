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

export const isImagePlan = (plan: FoundationPlan) => plan.preset === 'oci-image'

export const imageTag = (ref: string) => ref.split('@', 1)[0]
export function overlaps(items: FoundationMedia[] | undefined, draft: Platform, ref = '') {
  return !!items?.some(
    (m) => imageTag(m.imageRef ?? '') === imageTag(ref) && applies(m, draft, true),
  )
}

export function variants(plan: FoundationPlan, platform: Platform | undefined) {
  return platform ? (plan.media?.filter((m) => applies(m, platform, false)) ?? []) : []
}

export function forHost(plan: FoundationPlan, platform: Platform | undefined, image?: string) {
  const matched = variants(plan, platform).filter(
    (m) => !isImagePlan(plan) || (image && m.imageRef === image),
  )
  if (matched.length === 1) return matched[0]
}
