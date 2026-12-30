import { useMemo } from 'react'
import { useEnvironmentAccess } from '@/lib/env/access'

export function useAccess(env: string) {
  const { loading, access } = useEnvironmentAccess(env, 'deploy.record:read')
  const scope = useMemo(() => {
    if (!access) return
    const { has, key, current } = access
    const artifact = has('ops.record:read')
    const config = has('config.file:read')
    return {
      env,
      key,
      current,
      artifact,
      config,
      upload: artifact && has('ops.software:write'),
      create:
        artifact &&
        config &&
        has('env.settings:read') &&
        has('node.agent:read') &&
        has('release.release:execute'),
    }
  }, [access, env])
  return { loading, scope }
}

export type Access = NonNullable<ReturnType<typeof useAccess>['scope']>
