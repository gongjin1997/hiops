import { describe, expect, it } from 'vitest'
import { hasPermission, permissionsOf } from '../permission'
import { filterMenus, flattenMenus, isMenuActive } from '../menu'
import type { MenuItem } from '@/types/menu'

describe('hasPermission', () => {
  it('没有要求时总是允许', () => {
    expect(hasPermission([], undefined)).toBe(true)
    expect(hasPermission([], [])).toBe(true)
  })
  it('三种角色：只读什么都不能动，实施能动手，管理员还能管平台', () => {
    const can = (role: 'admin' | 'operator' | 'viewer') =>
      ['operate', 'manage'].filter((p) => hasPermission(permissionsOf(role), p))
    expect([can('viewer'), can('operator'), can('admin')]).toEqual([
      [],
      ['operate'],
      ['operate', 'manage'],
    ])
  })
  it('any / all 两种模式', () => {
    expect(hasPermission(['a:read'], ['a:read', 'a:write'])).toBe(true)
    expect(hasPermission(['a:read'], ['a:read', 'a:write'], 'all')).toBe(false)
  })
})

const menus: MenuItem[] = [
  { key: 'home', title: '首页', path: '/' },
  {
    key: 'sys',
    title: '系统',
    children: [{ key: 'u', title: '用户', path: '/system/users', permission: 'user:read' }],
  },
  { key: 'h', title: '主机', path: '/hosts', permission: 'host:read' },
]

describe('menu', () => {
  it('按权限过滤并去掉空分组', () => {
    const r = filterMenus(menus, ['host:read'])
    expect(r.map((m) => m.key)).toEqual(['home', 'h'])
  })
  it('拍平菜单带上层级', () => {
    const flat = flattenMenus(menus)
    expect(flat.find((m) => m.key === 'u')?.trail).toEqual(['系统', '用户'])
  })
  it('子路径也算激活，首页只在根路径激活', () => {
    expect(isMenuActive(menus[2], '/hosts/h-1')).toBe(true)
    expect(isMenuActive(menus[0], '/hosts')).toBe(false)
    expect(isMenuActive(menus[1], '/system/users')).toBe(true)
  })
})
