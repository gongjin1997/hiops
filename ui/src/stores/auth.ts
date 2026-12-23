import { create } from 'zustand'
import { menus as allMenus } from '@/config/menus'
import { filterMenus } from '@/lib/menu'
import { hasPermission, permissionsOf, type PermissionRequirement } from '@/lib/permission'
import type { Me } from '@/types/api'
import type { MenuItem } from '@/types/menu'

interface AuthState {
  /** 当前用户、设置、环境；没登录时是 null。登录凭据在 HttpOnly 的 cookie 里，页面碰不到 */
  me: Me | null
  permissions: string[]
  menus: MenuItem[]
  /** 每次登录、退出加一。晚到的旧请求说“没登录”时，用它认出来，不去动新的登录 */
  epoch: number
  setMe: (me: Me) => void
  clear: () => void
  can: (required: PermissionRequirement, mode?: 'any' | 'all') => boolean
}

export const useAuthStore = create<AuthState>()((set, get) => ({
  me: null,
  permissions: [],
  menus: [],
  epoch: 0,
  setMe: (me) => {
    const permissions = permissionsOf(me.user.role)
    const same = get().me?.user.id === me.user.id
    set({
      me,
      permissions,
      menus: filterMenus(allMenus, permissions),
      epoch: same ? get().epoch : get().epoch + 1,
    })
  },
  clear: () => set((s) => ({ me: null, permissions: [], menus: [], epoch: s.epoch + 1 })),
  can: (required, mode) => hasPermission(get().permissions, required, mode),
}))
