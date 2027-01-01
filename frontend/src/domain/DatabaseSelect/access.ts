import { useNavigation, useMe } from '@/lib/auth'
import { useEnvironments } from '@/lib/env'

export interface DatabaseAccess {
  actor: string
  write: boolean
}
export interface DatabaseEnvironment {
  id: string
  name: string
  class: string
}

// 管理页和工程内登记共用目标环境成员身份。环境列表中没有的环境只允许平台入口继续读取详情。
export function useDatabaseAccess(id: string) {
  const nav = useNavigation(id)
  const me = useMe()
  const envs = useEnvironments()
  const perms = nav.data?.permissions ?? []
  const actor = me.data?.user.id
  const loading = nav.isLoading || me.isLoading || envs.isLoading
  const failure = [nav, me, envs].find((q) => q.error)
  const access =
    !loading &&
    !failure &&
    actor &&
    id &&
    nav.data?.environmentId === id &&
    perms.includes('env.settings:read')
      ? { actor, write: perms.includes('env.settings:write') }
      : undefined
  return {
    loading,
    failure,
    access,
    platform: perms.includes('system.environment:read'),
    env: envs.data?.find((e) => e.id === id),
  }
}
