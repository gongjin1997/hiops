import { useEnvironmentAccess } from '@/lib/env/access'
import type { DictSpace } from '../api'
import L from './messages.json'

export function useAccessState(env: string, space: DictSpace) {
  const { loading, access } = useEnvironmentAccess(env, 'config.item:read', space)
  return {
    loading,
    access: access && {
      env,
      key: access.key,
      current: access.current,
      space,
      write: access.has('config.dictionary:write'),
    },
  }
}

export type Access = NonNullable<ReturnType<typeof useAccessState>['access']>
export function check(s: Access, signal?: AbortSignal, write = false) {
  if (signal?.aborted || !s.current() || (write && !s.write)) throw new Error(L.denied)
}
