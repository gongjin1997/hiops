import { queryOptions } from '@tanstack/react-query'
import { http } from '@/lib/http'
import type { Incoming, Package } from '@/types/api'

export const packagesQuery = () =>
  queryOptions({
    queryKey: ['packages'],
    queryFn: ({ signal }) => http.get<Package[]>('/packages', undefined, { signal }),
  })

const at = (p: Pick<Package, 'name' | 'version'>) =>
  `/packages/${p.name}/${encodeURIComponent(p.version)}`

export const packageApi = {
  upload: (
    file: File,
    opts: { replace?: boolean; onUploadProgress: (percent: number) => void; signal: AbortSignal },
  ) =>
    http.upload<Package>(`/packages${opts.replace ? '?replace=1' : ''}`, file, {
      onUploadProgress: opts.onUploadProgress,
      signal: opts.signal,
      silent: true,
    }),
  downloadUrl: (p: Pick<Package, 'name' | 'version'>) => `/api${at(p)}/download`,
  remove: (p: Package) => http.delete(at(p)),
  /** 平台服务器导入目录里的文件 */
  incoming: (signal?: AbortSignal) => http.get<Incoming[]>('/incoming', undefined, { signal }),
  import: (name: string, replace: boolean) =>
    http.post<Package>('/incoming', { name, replace }, { timeout: 0 }),
  /** 把自带的示例包放进库里 */
  addSamples: () => http.post('/sample'),
}
