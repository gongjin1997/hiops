// 执行节点一族页面的权限：平台权限和当前环境的权限都要有，导航数据必须就是当前环境的。
import type { Navigation } from '@/lib/auth'

export function hasNodeAccess(nav: Navigation | undefined, env: string, ...extra: string[]) {
  return (
    !!env &&
    nav?.environmentId === env &&
    ['node.agent:read', ...extra].every(
      (key) => nav.permissions?.includes(key) && nav.envPermissions?.includes(key),
    )
  )
}

export function canInspect(nav: Navigation | undefined, env: string) {
  return hasNodeAccess(nav, env, 'node.inspect:execute')
}

/** 按主机逐台巡检还要能看当前环境的资产。 */
export function canInspectHosts(nav: Navigation | undefined, env: string) {
  return hasNodeAccess(nav, env, 'node.inspect:execute', 'cmdb.asset:read')
}
