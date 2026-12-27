import { useSyncExternalStore } from 'react'
import { readPref, writePref } from '@/lib/prefs'

/** 外观：浅色、深色、跟随系统。首次渲染前由 public/assets/boot-v1.js 先加好 dark，两处的键名和取值要一致。 */
export type Theme = 'light' | 'dark' | 'system'

const KEY = 'theme'
const listeners = new Set<() => void>()
const query = () =>
  typeof window.matchMedia === 'function' ? window.matchMedia('(prefers-color-scheme: dark)') : null

export const getTheme = (): Theme => {
  const v = readPref<unknown>(KEY, 'system')
  return v === 'light' || v === 'dark' ? v : 'system'
}
export const isDark = () => {
  const t = getTheme()
  return t === 'dark' || (t === 'system' && !!query()?.matches)
}

function apply() {
  document.documentElement.classList.toggle('dark', isDark())
  listeners.forEach((f) => f())
}

export function setTheme(theme: Theme) {
  writePref(KEY, theme)
  apply()
}

/** 应用启动时调用一次：跟随系统时，系统切换立即生效。 */
export function watchTheme() {
  apply()
  query()?.addEventListener?.('change', apply)
}

const subscribe = (f: () => void) => {
  listeners.add(f)
  return () => listeners.delete(f)
}
export const useTheme = () => useSyncExternalStore(subscribe, getTheme)
/** 图表、编辑器这类自己画颜色的组件用它，切换外观时重画。 */
export const useDark = () => useSyncExternalStore(subscribe, isDark)
