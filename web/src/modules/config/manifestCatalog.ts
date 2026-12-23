import { skipToken, useQuery, useQueryClient } from '@tanstack/react-query'
import { authKeys, type Me, type Navigation } from '@/lib/auth'
import { envKeys, type Environment } from '@/lib/env'
import { api, enc } from '@/lib/request/client'
import type { Option } from '@/domain/VersionChoice/candidates'
import M from './manifestMessages.json'

interface ProductVersion {
  id: string
  product: string
  version: string
  name?: string
  scope: string
  status?: string
  envId?: string
  services?: { name: string; deployMode: string }[]
}

// 环境列表只含就绪版本，服务目录在版本详情中。一次只读选中的版本。
export function visibleVersions(env: string, versions: ProductVersion[], sourceId?: string) {
  const visible = versions.filter(
    (v) =>
      (v.status === undefined || v.status === 'ready') &&
      ((v.scope === 'platform' && !v.envId) || (v.scope === 'env_local' && v.envId === env)),
  )
  const source = visible.find((v) => v.id === sourceId)
  return source ? visible.filter((v) => v.product === source.product) : visible
}

export function containerServices(env: string, selected?: ProductVersion, detail?: ProductVersion) {
  if (
    !selected ||
    !detail ||
    selected.id !== detail.id ||
    selected.product !== detail.product ||
    selected.version !== detail.version ||
    selected.scope !== detail.scope ||
    !visibleVersions(env, [detail]).length
  )
    return []
  return [
    ...new Set(
      detail.services?.filter((s) => s.deployMode === 'container' && s.name).map((s) => s.name),
    ),
  ]
}

function scope(env: string, nav?: Navigation, me?: Me, envs?: Environment[]) {
  const user = me?.user
  const targets = envs?.filter((e) => e.id === env)
  const app = targets?.length === 1 && targets[0].appId
  if (
    !user?.id ||
    !app ||
    !nav ||
    nav.environmentId !== env ||
    !Array.isArray(nav.permissions) ||
    !['config.file:read', 'config.file:write', 'delivery.project:read'].every((p) =>
      nav.permissions.includes(p),
    ) ||
    !['env.settings:read', 'system.environment:read'].some((p) => nav.permissions.includes(p))
  )
    return
  return JSON.stringify([env, app, user.subjectType, user.id])
}

export function useCreateScope(env: string) {
  const client = useQueryClient()
  const nav = useQuery<Navigation>({ queryKey: authKeys.navigation(env), queryFn: skipToken })
  const me = useQuery<Me>({ queryKey: authKeys.me, queryFn: skipToken })
  const envs = useQuery<Environment[]>({ queryKey: envKeys.list, queryFn: skipToken })
  const key =
    !nav.error && !me.error && !envs.error ? scope(env, nav.data, me.data, envs.data) : undefined
  const current = () => {
    const latest = client.getQueryState<Navigation>(authKeys.navigation(env))
    const actor = client.getQueryState<Me>(authKeys.me)
    const list = client.getQueryState<Environment[]>(envKeys.list)
    return (
      !!key &&
      !latest?.error &&
      !actor?.error &&
      !list?.error &&
      key === scope(env, latest?.data, actor?.data, list?.data)
    )
  }
  return { key, current }
}

// 版本只用于限定容器服务。服务名仍是保存接口的路径标识，不能由展示文案推断。
export async function readServices(env: string, selected: Option | undefined, signal: AbortSignal) {
  if (
    !selected?.value ||
    /[\\/\p{Cc}]/u.test(selected.value) ||
    ['.', '..'].includes(selected.value)
  )
    throw new Error(M.changed)
  const detail = await api.get<ProductVersion>('/system/product-versions/' + enc(selected.value), {
    signal,
    expectedStatus: 200,
    get skipAuthRedirect() {
      return signal.aborted
    },
  })
  if (
    detail?.id !== selected.value ||
    !detail.product ||
    !detail.version ||
    [detail.product, detail.version, detail.name].filter(Boolean).join(' · ') !== selected.label ||
    !visibleVersions(env, [detail]).length ||
    (detail.services != null && !Array.isArray(detail.services))
  )
    throw new Error(M.changed)
  return containerServices(env, detail, detail).filter(
    (v) =>
      typeof v === 'string' && v === v.trim() && !/[\\/\p{Cc}]/u.test(v) && v !== '.' && v !== '..',
  )
}

export function useManifestServices(env: string, key: string, selected?: Option) {
  return useQuery({
    queryKey: [env, 'config', 'manifest-services', key, selected],
    queryFn: ({ signal }) => readServices(env, selected, signal),
    enabled: !!selected,
    retry: false,
    gcTime: 0,
    staleTime: 0,
    refetchOnWindowFocus: false,
  })
}
