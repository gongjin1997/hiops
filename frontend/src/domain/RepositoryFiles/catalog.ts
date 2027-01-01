import { validPlatform } from './platform'
import type { CatalogArtifact } from '@/api/schema'
import { validSegment } from '@/lib/request/identifiers'

// 产品版本登记会同时改变软件仓库和发布选项。发布列表还按当前会话的权限分开缓存。
export const softwareCatalog = (env: string) => [env, 'software', 'catalog'] as const
export const warehousePackages = (env: string) => [...softwareCatalog(env), 'warehouse'] as const
export const releasePackages = (env: string) => [...softwareCatalog(env), 'release'] as const

export function validArtifact(a: CatalogArtifact) {
  return (
    validSegment(a?.id) &&
    validPlatform(a.platform) &&
    typeof a.name === 'string' &&
    !!a.name &&
    typeof a.version === 'string' &&
    !!a.version &&
    validSegment(a.filename) &&
    typeof a.sha256 === 'string' &&
    /^[a-f0-9]{64}$/.test(a.sha256) &&
    Number.isSafeInteger(a.size) &&
    a.size >= 0
  )
}
