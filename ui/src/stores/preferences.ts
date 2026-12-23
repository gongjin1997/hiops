import { create } from 'zustand'
import { createJSONStorage, persist } from 'zustand/middleware'
import { appConfig } from '@/config/app'
import { storage } from '@/lib/storage'
import type { ThemeMode } from '@/lib/theme'

export type TableDensity = 'comfortable' | 'compact'

interface PreferencesState {
  /** 列表默认每页条数 */
  pageSize: number
  /** 表格密度 */
  density: TableDensity
  /** 各列表隐藏的列，key 是表格 id */
  hiddenColumns: Record<string, string[]>
  /** 各列表拖动调整过的列宽，key 是表格 id */
  columnSizes: Record<string, Record<string, number>>
  /** 最近访问的页面 */
  recent: Array<{ path: string; title: string; at: number }>
  /** 侧栏是否收起（只显示图标） */
  sidebarCollapsed: boolean
  /** 侧栏里收起的菜单分组 */
  closedGroups: string[]
  /** 外观：浅色、深色、跟随系统 */
  theme: ThemeMode
  setPageSize: (n: number) => void
  setDensity: (d: TableDensity) => void
  setHiddenColumns: (tableId: string, cols: string[]) => void
  setColumnSizes: (tableId: string, sizes: Record<string, number> | undefined) => void
  pushRecent: (path: string, title: string) => void
  toggleSidebar: () => void
  toggleGroup: (key: string) => void
  setTheme: (t: ThemeMode) => void
  reset: () => void
}

const defaults = {
  pageSize: appConfig.pagination.pageSize,
  density: 'comfortable' as TableDensity,
  hiddenColumns: {},
  columnSizes: {} as Record<string, Record<string, number>>,
  recent: [],
  sidebarCollapsed: false,
  closedGroups: [] as string[],
  theme: 'light' as ThemeMode,
}

export const usePreferences = create<PreferencesState>()(
  persist(
    (set) => ({
      ...defaults,
      setPageSize: (pageSize) => set({ pageSize }),
      setDensity: (density) => set({ density }),
      setHiddenColumns: (tableId, cols) =>
        set((s) => ({ hiddenColumns: { ...s.hiddenColumns, [tableId]: cols } })),
      setColumnSizes: (tableId, sizes) =>
        set((s) => {
          const next = { ...s.columnSizes }
          if (sizes) next[tableId] = sizes
          else delete next[tableId]
          return { columnSizes: next }
        }),
      pushRecent: (path, title) =>
        set((s) => ({
          recent: [
            { path, title, at: Date.now() },
            ...s.recent.filter((r) => r.path !== path),
          ].slice(0, 8),
        })),
      toggleSidebar: () => set((s) => ({ sidebarCollapsed: !s.sidebarCollapsed })),
      toggleGroup: (key) =>
        set((s) => ({
          closedGroups: s.closedGroups.includes(key)
            ? s.closedGroups.filter((k) => k !== key)
            : [...s.closedGroups, key],
        })),
      setTheme: (theme) => set({ theme }),
      reset: () => set(defaults),
    }),
    { name: 'preferences', storage: createJSONStorage(() => storage.raw) },
  ),
)
