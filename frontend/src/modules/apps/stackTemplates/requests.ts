import { hasUnsupportedType } from '../stepInputs'
import { useQuery } from '@tanstack/react-query'
import { envApi } from '@/lib/env'
import { api } from '@/lib/request/client'
import { appsKeys, type DeployTemplate, type TemplateStep } from '../api'
import { hasRevision, templateOptions, useAppId, validVersion } from '../versions/requests'
import M from './messages.json'

type Scoped = { envId?: string; environmentId?: string; appId?: string }
type Result = Scoped & {
  items: DeployTemplate[]
  page?: number
  pageSize?: number
  total?: number
  tabTotal?: number
}
export type StackChoice = { id: string; version: string; revision: string }

export function inScope(value: unknown, env: string, app: string | undefined) {
  const row = value as Scoped | undefined
  return (
    (row?.envId === undefined || row.envId === env) &&
    (row?.environmentId === undefined || row.environmentId === env) &&
    (row?.appId === undefined || row.appId === app)
  )
}

const count = (n: unknown): n is number =>
  typeof n === 'number' && Number.isSafeInteger(n) && n >= 0

export function useStackTemplates(env: string, page: number, pageSize: number, q: string) {
  const app = useAppId(env)
  const params = { page, pageSize, q: q || undefined }
  return useQuery({
    queryKey: [...appsKeys.templates(env), app, 'stack-picker', params],
    gcTime: 0,
    staleTime: 0,
    retry: false,
    refetchOnWindowFocus: false,
    queryFn: async ({ signal }) => {
      const data = await api.get<Result>(envApi(env, '/deploy/templates'), {
        query: params,
        signal,
      })
      if (
        !inScope(data, env, app) ||
        !Array.isArray(data?.items) ||
        data.items.some(
          (t) =>
            typeof t?.id !== 'string' ||
            !t.id.trim() ||
            typeof t.name !== 'string' ||
            !t.name.trim() ||
            !inScope(t, env, app),
        ) ||
        new Set(data.items.map((t) => t.id)).size !== data.items.length ||
        (data.page !== undefined && data.page !== page) ||
        (data.pageSize !== undefined && data.pageSize !== pageSize)
      )
        throw new Error(M.unavailable)

      const { items, total, tabTotal } = data
      if (data.page === undefined && data.pageSize === undefined) {
        const keyword = q.toLowerCase()
        return {
          items: items.filter(
            (t) =>
              !keyword ||
              t.name.toLowerCase().includes(keyword) ||
              (typeof t.version === 'string' && t.version.toLowerCase().includes(keyword)),
          ),
        }
      }
      if (
        data.page === undefined ||
        data.pageSize === undefined ||
        !count(total) ||
        !count(tabTotal) ||
        (q ? total > tabTotal : total !== tabTotal) ||
        items.length !== Math.min(pageSize, Math.max(0, total - (page - 1) * pageSize))
      )
        return { items }
      return { items, total }
    },
  })
}

// 创建接口按版本号取当时的修订。确认有覆盖参数的切换或提交前，复核未固定修订的版本详情。
export async function checkCurrent(
  env: string,
  app: string | undefined,
  choice: StackChoice,
  signal: AbortSignal,
  steps?: TemplateStep[],
) {
  if (!choice.id || !validVersion(choice.version) || !hasRevision(choice.revision)) return false
  const options = templateOptions(env, app, choice.id, { version: choice.version })
  const row = await options.queryFn({ signal })
  if (
    steps &&
    (row.steps.length !== steps.length ||
      row.steps.some((step, i) => {
        const original = steps[i]
        return (
          step.key !== original.key ||
          step.type !== original.type ||
          !!step.disable !== !!original.disable ||
          !!step.legacyCustom !== !!original.legacyCustom
        )
      }))
  )
    return false
  return (
    !signal.aborted &&
    inScope(row, env, app) &&
    row.revision === choice.revision &&
    !hasUnsupportedType(row.steps)
  )
}
