import type { Role } from '@/types/api'

/**
 * 三种角色对应的权限。只有两个权限码，因为后端也只分这两档：
 * operate 是能动手（装、改、卸、接机器、传包），manage 是能管平台（环境、用户、设置）。
 */
export type Permission = 'operate' | 'manage'
export type PermissionRequirement = string | string[] | undefined

const byRole: Record<Role, Permission[]> = {
  viewer: [],
  operator: ['operate'],
  admin: ['operate', 'manage'],
}
export const permissionsOf = (role: Role): Permission[] => byRole[role] ?? []

export function hasPermission(
  owned: readonly string[] | undefined,
  required: PermissionRequirement,
  mode: 'any' | 'all' = 'any',
) {
  if (!required || (Array.isArray(required) && required.length === 0)) return true
  const list = Array.isArray(required) ? required : [required]
  const check = (p: string) => !!owned?.includes(p)
  return mode === 'all' ? list.every(check) : list.some(check)
}
