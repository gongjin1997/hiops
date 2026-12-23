import type { MenuItem } from '@/types/menu'

/** 左侧菜单。permission 是能看到它的权限，见 lib/permission.ts。 */
export const menus: MenuItem[] = [
  { key: 'installs', title: '安装部署', path: '/installs', icon: 'rocket' },
  { key: 'hosts', title: '主机资产', path: '/hosts', icon: 'server' },
  { key: 'packages', title: '安装包库', path: '/packages', icon: 'boxes' },
  { key: 'events', title: '操作记录', path: '/events', icon: 'history' },
  { key: 'settings', title: '系统设置', path: '/settings', icon: 'settings', permission: 'manage' },
]
