import type { TargetPlatform as Platform, LinuxRelease } from '@/api/schema'
import { msg } from '@/i18n'

export function platformLabel({ distribution: d, arch }: Platform) {
  return [[d.id, d.version, d.variant].filter(Boolean).join(' '), d.build, arch]
    .filter(Boolean)
    .join(msg.common.titleSep)
}

const part = /^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$/
export const validDistribution = (d: LinuxRelease) =>
  part.test(d.id) &&
  part.test(d.version) &&
  (!d.variant || part.test(d.variant)) &&
  (!d.build ||
    (d.build.trim() === d.build &&
      !/\p{Cc}/u.test(d.build) &&
      new TextEncoder().encode(d.build).length <= 256))

export function applies(m: Platform, target: Platform, adding: boolean) {
  const a = m.distribution,
    b = target.distribution
  const covers = (x?: string, y?: string) => !x || x === y || (adding && !y)
  return (
    m.arch === target.arch &&
    a.id === b.id &&
    a.version === b.version &&
    covers(a.variant, b.variant) &&
    covers(a.build, b.build)
  )
}

export function validPlatform(p?: Platform) {
  if (p === undefined) return true
  const d = p?.distribution
  return (
    !!d &&
    (p.arch === 'amd64' || p.arch === 'arm64') &&
    typeof d.id === 'string' &&
    typeof d.version === 'string' &&
    (d.variant === undefined || typeof d.variant === 'string') &&
    (d.build === undefined || typeof d.build === 'string') &&
    Object.keys(p).every((key) => key === 'arch' || key === 'distribution') &&
    Object.keys(d).every((key) => ['id', 'version', 'variant', 'build'].includes(key)) &&
    validDistribution(d)
  )
}
export function samePlatform(a?: Platform, b?: Platform) {
  if (!a || !b) return a === b
  return applies(a, b, false) && applies(b, a, false)
}
