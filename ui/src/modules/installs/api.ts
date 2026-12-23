import { queryOptions } from '@tanstack/react-query'
import { http } from '@/lib/http'
import { live } from '@/modules/hosts/api'
import type { InstallDetail, InstallRow } from '@/types/api'

/** removed 时看的是已卸载的 */
export const installsQuery = (env: string, removed = false) =>
  queryOptions({
    queryKey: ['installs', env, removed],
    queryFn: ({ signal }) =>
      http.get<InstallRow[]>('/installs', { env, removed: removed ? 1 : undefined }, { signal }),
    enabled: !!env,
    // 有正在做的就盯紧一点
    refetchInterval: ({ state }) => (state.data?.some((i) => i.status === 'running') ? 1500 : live),
  })

export const installQuery = (id: string) =>
  queryOptions({
    queryKey: ['install', id],
    queryFn: ({ signal }) => http.get<InstallDetail>(`/installs/${id}`, undefined, { signal }),
    enabled: !!id,
    refetchInterval: ({ state }) => (state.data?.status === 'running' ? 1000 : live),
  })

/** 装一套或者改一套时填的 */
export interface InstallBody {
  version: string
  hosts?: Record<string, string[]>
  params?: Record<string, string>
  sources?: Record<string, string>
}

export const installApi = {
  create: (v: InstallBody & { env: string; name: string; package: string; like?: string }) =>
    http.post<{ id: string }>('/installs', v),
  /** base 是照着哪次改动填的，中途别人改过的话平台会拦下来 */
  change: (id: string, v: (InstallBody | { back: true }) & { base: string }) =>
    http.put(`/installs/${id}`, v),
  rename: (id: string, name: string) => http.put(`/installs/${id}/name`, { name }),
  check: (id: string) => http.post(`/installs/${id}/check`),
  uninstall: (id: string, skipOffline: boolean) =>
    http.post(`/installs/${id}/uninstall`, { skipOffline }),
  /** 只删记录，机器上的东西不动 */
  forget: (id: string) => http.delete(`/installs/${id}`),
  secret: async (id: string, name: string) =>
    (await http.post<{ value: string }>(`/installs/${id}/secret`, { name })).value,
  exportUrl: (env: string) => `/api/export.csv?env=${encodeURIComponent(env)}`,
}
