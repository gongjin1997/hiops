import { queryOptions } from '@tanstack/react-query'
import { http } from '@/lib/http'
import type { Facts, Host, HostDetail } from '@/types/api'
import { size } from '@/lib/time'

/** 机器上下线、别人装了东西，几秒内能看到 */
export const live = 5000

export const hostsQuery = (env: string) =>
  queryOptions({
    queryKey: ['hosts', env],
    queryFn: ({ signal }) => http.get<Host[]>('/hosts', { env }, { signal }),
    enabled: !!env,
    refetchInterval: live,
  })

export const hostQuery = (id: string) =>
  queryOptions({
    queryKey: ['host', id],
    queryFn: ({ signal }) => http.get<HostDetail>(`/hosts/${id}`, undefined, { signal }),
    refetchInterval: live,
  })

export interface SSHJoin {
  env: string
  /** 机器访问平台用的地址 */
  server: string
  address: string
  user: string
  password: string
  key: string
}

export const hostApi = {
  /** 接入命令里的口令，同一个人在同一个环境里总是同一个 */
  joinToken: (env: string) => http.post<{ token: string }>('/hosts/join', { env }),
  joinOverSSH: (v: SSHJoin) => http.post('/hosts/ssh', v, { timeout: 0, silent: true }),
  update: (id: string, v: { name: string; ip: string; env: string }) => http.put(`/hosts/${id}`, v),
  remove: (id: string) => http.delete(`/hosts/${id}`),
}

/** 哪个分区剩得最多，数据多半就放在那里。没报上来时返回 undefined */
export const freeDisk = (f: Facts): number | undefined =>
  f.disks?.length ? Math.max(...f.disks.map((d) => d.free)) : undefined

/** 一句话说清机器多大：4 核 · 8 GB · 磁盘剩 50 GB */
export const sizeText = (f: Facts) =>
  [
    `${f.cpu} 核`,
    size(f.memory),
    ...(f.disks?.length ? [`磁盘剩 ${size(freeDisk(f)!)}`] : []),
  ].join(' · ')

export const installNames = (h: Host) => h.installs.map((i) => i.name).join('、')
