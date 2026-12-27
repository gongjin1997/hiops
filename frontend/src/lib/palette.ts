import { useMemo } from 'react'
import { useDark } from '@/lib/theme'

/*
 * 脚本里要用到颜色时的唯一出处：取值都来自 src/styles/globals.css 的变量，深浅色由变量自己切换。
 * SVG、编辑器这类由浏览器解析样式的用 cssVar；图表画在画布上，读不懂变量，用 useColors 取当前外观下的实际值。
 */

/** cssVar('foreground') → hsl(var(--foreground)) */
export const cssVar = (name: string, alpha?: number) =>
  `hsl(var(--${name})${alpha === undefined ? '' : ` / ${alpha}`})`

/** 当前外观下的实际颜色，写成带逗号的 hsl()，画布和图表库都认得。 */
export function readColor(name: string, alpha = 1): string {
  const raw = getComputedStyle(document.documentElement).getPropertyValue(`--${name}`).trim()
  const [h, s, l] = raw.split(/\s+/)
  if (!l) return alpha < 1 ? `rgba(120, 116, 108, ${alpha})` : 'rgb(120, 116, 108)'
  return alpha < 1 ? `hsla(${h}, ${s}, ${l}, ${alpha})` : `hsl(${h}, ${s}, ${l})`
}

/** 画布取色：切换外观后返回新的函数，放进 useMemo、useEffect 的依赖里就会重画。 */
export function useColors() {
  const dark = useDark()
  // eslint-disable-next-line react-hooks/exhaustive-deps
  return useMemo(() => (name: string, alpha?: number) => readColor(name, alpha), [dark])
}

export const FONT =
  '"Figtree Variable", "Noto Sans SC Variable", "PingFang SC", "Microsoft YaHei", sans-serif'
export const FONT_MONO =
  'ui-monospace, SFMono-Regular, Menlo, Consolas, "Liberation Mono", monospace'
