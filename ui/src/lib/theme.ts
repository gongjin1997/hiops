/**
 * 浅色 / 深色 / 跟随系统。切换只是给 <html> 加或去掉 dark 类，颜色都在 globals.css 的 .dark 里。
 * public/theme.js 里有一段同样的逻辑，在页面渲染前先加上 dark，刷新时不闪白。
 */
export type ThemeMode = 'light' | 'dark' | 'system'

const media = () =>
  typeof window !== 'undefined' && window.matchMedia
    ? window.matchMedia('(prefers-color-scheme: dark)')
    : null

export function resolveTheme(mode: ThemeMode): 'light' | 'dark' {
  if (mode === 'system') return media()?.matches ? 'dark' : 'light'
  return mode
}

export function applyTheme(mode: ThemeMode) {
  const dark = resolveTheme(mode) === 'dark'
  const root = document.documentElement
  root.classList.toggle('dark', dark)
  // 浏览器自己的控件（滚动条、日期框）也跟着变
  root.style.colorScheme = dark ? 'dark' : 'light'
  document
    .querySelector('meta[name="theme-color"]')
    ?.setAttribute('content', dark ? '#191817' : '#fcfcfb')
}

/** 跟随系统时，系统切换深浅色要实时跟着变；返回取消监听的函数 */
export function watchSystemTheme(onChange: () => void) {
  const m = media()
  if (!m) return () => {}
  // Chrome 88 已支持 addEventListener；老 Safari 只有 addListener
  if (m.addEventListener) {
    m.addEventListener('change', onChange)
    return () => m.removeEventListener('change', onChange)
  }
  m.addListener(onChange)
  return () => m.removeListener(onChange)
}

export const themeLabels: Record<ThemeMode, string> = {
  light: '浅色',
  dark: '深色',
  system: '跟随系统',
}
