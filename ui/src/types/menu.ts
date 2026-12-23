/** 菜单项。icon 是图标名，见 components/common/icon.tsx。 */
export interface MenuItem {
  key: string
  title: string
  path?: string
  icon?: string
  /** 需要的权限，没有就不显示 */
  permission?: string
  /** 子菜单，在左侧导航里显示为可折叠的分组 */
  children?: MenuItem[]
  /** 分组默认收起。当前页面在组里时总是展开 */
  collapsed?: boolean
  external?: boolean
  badge?: string
}
