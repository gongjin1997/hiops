import type { MenuItem } from '@/types/menu'
import { hasPermission } from './permission'

/** 按权限过滤菜单，没有可见子项的分组也会被去掉 */
export function filterMenus(items: MenuItem[], permissions: string[]): MenuItem[] {
  const out: MenuItem[] = []
  for (const item of items) {
    if (item.permission && !hasPermission(permissions, item.permission)) continue
    if (item.children) {
      const children = filterMenus(item.children, permissions)
      if (children.length === 0 && !item.path) continue
      out.push({ ...item, children })
    } else {
      out.push(item)
    }
  }
  return out
}

/** 拍平成带路径的列表（全局搜索用） */
export function flattenMenus(
  items: MenuItem[],
  parents: string[] = [],
): Array<MenuItem & { trail: string[] }> {
  return items.flatMap((m) => {
    const trail = [...parents, m.title]
    const self = m.path ? [{ ...m, trail }] : []
    return [...self, ...(m.children ? flattenMenus(m.children, trail) : [])]
  })
}

/** 当前路径是否属于这个菜单（子路径也算） */
export function isMenuActive(item: MenuItem, pathname: string): boolean {
  if (item.path) {
    if (item.path === '/') return pathname === '/'
    if (pathname === item.path || pathname.startsWith(`${item.path}/`)) return true
  }
  return !!item.children?.some((c) => isMenuActive(c, pathname))
}
