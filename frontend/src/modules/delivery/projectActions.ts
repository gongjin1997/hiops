import { useQueryClient, type QueryKey } from '@tanstack/react-query'
import { msg } from '@/i18n'
import { useAction } from '@/lib/query/action'
import { ApiError, isApiError } from '@/lib/request/errors'
import { deliveryKeys } from './api'

export function rejectedCommand(error: unknown): error is ApiError {
  return isApiError(error) && (error.status === 409 || error.status === 422)
}

/** 门控拒绝的顶层消息可能只是摘要，具体原因在 violations 或 fields 里。 */
export function commandError(error: ApiError): ApiError {
  const reasons = new Set([error.message])
  const violations = error.details.violations
  if (Array.isArray(violations)) {
    for (const v of violations) {
      if (typeof v?.message === 'string' && v.message.trim()) reasons.add(v.message)
    }
  }
  for (const field of error.fieldErrors) reasons.add(field.message)
  return new ApiError(
    error.status,
    [...reasons].join(msg.common.titleSep),
    error.code,
    error.details,
    error.body,
  )
}

/** 工程命令成功或被状态、门控拒绝后都重读详情。弹窗由调用方决定是否保留。 */
export function useProjectAction<V = void, R = unknown>(
  env: string,
  projectId: string,
  fn: (vars: V) => Promise<R>,
  options: {
    invalidate?: readonly QueryKey[]
    success?: string | ((result: R) => string)
    onSuccess?: () => void
    errorToast?: boolean
  } = {},
) {
  const client = useQueryClient()
  const project = deliveryKeys.project(env, projectId)
  return useAction(
    async (vars: V) => {
      try {
        return await fn(vars)
      } catch (error) {
        if (!rejectedCommand(error)) throw error
        // 409 时 useAction 自己会重读工程
        if (error.status === 422) void client.invalidateQueries({ queryKey: project })
        void client.invalidateQueries({ queryKey: deliveryKeys.prechecks(env, projectId) })
        throw commandError(error)
      }
    },
    { ...options, invalidate: [project, ...(options.invalidate ?? [])] },
  )
}
