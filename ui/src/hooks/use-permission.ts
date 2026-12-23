import { useAuthStore } from '@/stores/auth'
import { hasPermission, type PermissionRequirement } from '@/lib/permission'

/** 判断当前用户是否有权限：const canEdit = usePermission('host:write') */
export function usePermission(required: PermissionRequirement, mode: 'any' | 'all' = 'any') {
  const permissions = useAuthStore((s) => s.permissions)
  return hasPermission(permissions, required, mode)
}
