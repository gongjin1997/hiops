// 环境上下文（DESIGN.md「环境上下文」）：页面的环境只取自地址；所有业务请求显式带环境；切换后留在原处。
import type { EnvironmentView as Environment } from '@/api/schema'
import { useQuery } from '@tanstack/react-query'
import { useParams } from '@/lib/router'
import { api, enc } from '@/lib/request/client'
import { msg } from '@/i18n'
import { sectionGroups, planningPath, planningTabs } from './sections'
import type { Tone } from '@/lib/status'

export type EnvClass = 'production' | 'staging' | 'development' | 'custom'

export type { Environment }

export const envKeys = { list: ['environments'] as const }

/** 环境内接口的路径前缀：/environments/{env}（环境 ID 做 URL 编码）。 */
export const envApi = (env: string, sub = ''): string => `/environments/${enc(env)}${sub}`

/** 环境内页面的地址前缀：/console/env/{env}。 */
export const envHref = (env: string, sub = ''): string =>
  `/console/env/${enc(env)}${sub ? (sub.startsWith('/') ? sub : `/${sub}`) : ''}`

export function useEnvironments() {
  return useQuery({
    queryKey: envKeys.list,
    queryFn: () => api.get<Environment[]>('/environments'),
    staleTime: 60_000,
  })
}

/** 地址里的环境 ID（已解码）。平台级页面返回 undefined。 */
export function useEnvId(): string | undefined {
  const { env } = useParams()
  return env
}

/** 地址里的环境 ID；只能在环境内页面里用。 */
export function useRequiredEnvId(): string {
  const env = useEnvId()
  if (!env) throw new Error('useRequiredEnvId must be used under /console/env/:env')
  return env
}

export function useCurrentEnvironment(): { env: Environment | undefined; loading: boolean } {
  const id = useEnvId()
  const q = useEnvironments()
  return { env: q.data?.find((e) => e.id === id), loading: q.isLoading }
}

/** 更新会话默认环境（只决定地址里没有环境时落到哪里，不决定显示哪份数据）。 */
export const selectSessionEnvironment = (environmentId: string) =>
  api.post<void>('/session/environment', { environmentId })

/** 环境类型的固定视觉：颜色之外必须有文字（DESIGN.md「环境上下文」）。 */
export const ENV_CLASS_TONE: Record<EnvClass, Tone> = {
  production: 'error',
  staging: 'warning',
  development: 'success',
  custom: 'neutral',
}

export const normalizeEnvClass = (c: string | undefined): EnvClass =>
  c === 'production' || c === 'staging' || c === 'development' ? c : 'custom'

/** 生产执行的确认参数（DESIGN.md「危险操作与生产确认」、Z6）：非生产环境返回空字段，生产环境要求输入环境名称确认。 */
export function productionConfirmMeta(
  envObj: Environment | undefined,
  fallbackEnvId: string,
): {
  isProd: boolean
  confirmEnvironment?: string
  confirmProps: {
    danger?: boolean
    typeToConfirm?: string
    typeKind?: 'environment'
    productionLabel?: string
  }
} {
  const isProd = normalizeEnvClass(envObj?.class) === 'production'
  if (!isProd) return { isProd: false, confirmEnvironment: undefined, confirmProps: {} }
  const name = envObj?.name || fallbackEnvId
  return {
    isProd: true,
    confirmEnvironment: name,
    confirmProps: {
      danger: true,
      typeToConfirm: name,
      typeKind: 'environment',
      productionLabel: msg.common.productionTarget(name),
    },
  }
}

/** 环境面板的排序：生产、预发布、开发、自定义，同类按名称。 */
export function sortEnvironments(list: Environment[]): Environment[] {
  const rank: Record<EnvClass, number> = { production: 0, staging: 1, development: 2, custom: 3 }
  return [...list].sort((a, b) => {
    const d = rank[normalizeEnvClass(a.class)] - rank[normalizeEnvClass(b.class)]
    return d !== 0 ? d : a.name.localeCompare(b.name, 'zh-CN')
  })
}

// 只有页签和分区在切换环境时仍有意义。对象标识可能是任意短名称，不能根据长度或数字判断。
const sharedSections = new Set([
  'assets/nodes/inspection',
  ...planningTabs.map((t) => planningPath + '/' + t),
  ...Object.values(sectionGroups)
    .flat()
    .map((s) => s.path),
])
const environmentFilters: Record<string, readonly string[]> = {
  'api/apis': ['appId'],
  'api/calls': ['ruleId'],
  'assets/hosts': ['tree', 'node', 'treeEnv', 'region'],
  'assets/topology': ['node', 'treeEnv', 'region'],
  'config/items': ['label'],
  [planningPath]: ['versionId'],
  'delivery/versions': ['service', 'view'],
  'monitor/alerts': ['checkId'],
  'monitor/checks': ['check'],
  'monitor/metrics': ['route'],
  'ops/commands': ['scriptId'],
  'ops/runs': ['range', 'from', 'to'],
  'apps/records': ['application', 'serviceName', 'publish'],
}

/** 切换环境保留所在列表和通用筛选。详情与新建页回到所属列表，游标和对象标识不跨环境。 */
export function switchEnvPath(
  pathname: string,
  search: string,
  toEnv: string,
  listPath: string | null,
): string {
  const match = pathname.match(/^\/console\/env\/([^/]+)(?:\/(.*))?$/)
  const root = envHref(toEnv)
  if (!match) return root + '/home'
  if (match[1] === enc(toEnv)) return pathname + search
  const rest = match[2]?.replace(/\/+$/, '') || 'home'
  if (listPath && rest.startsWith(listPath + '/')) {
    const tab = listPath === 'assets/topology'
    if (!tab && !sharedSections.has(rest)) {
      const section = Array.from(sharedSections).find(
        (s) => s.startsWith(listPath + '/') && rest.startsWith(s + '/'),
      )
      return root + '/' + (section ?? listPath)
    }
  }
  if (search && listPath && rest !== 'home') {
    const query = new URLSearchParams(search)
    const keys = ['page', 'before']
    for (const [path, fields] of Object.entries(environmentFilters)) {
      if (rest === path || rest.startsWith(path + '/')) keys.push(...fields)
    }
    if (keys.some((key) => query.has(key))) {
      for (const key of keys) query.delete(key)
      const qs = query.toString()
      search = qs ? '?' + qs : ''
    }
  }
  return root + '/' + rest + search
}

type Scoped = { projectId?: string; environmentId?: string; envId?: string }
export function belongsToEnv(row: unknown, env: string) {
  if (!row || typeof row !== 'object') return false
  const r = row as Scoped
  return [r.projectId, r.environmentId, r.envId].every((v) => v === undefined || v === env)
}
