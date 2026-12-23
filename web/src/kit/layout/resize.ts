import * as React from 'react'

/** 可拖动的栏宽：鼠标拖动或左右方向键调整，双击恢复。只在这次打开的页面里有效。 */
export function usePaneSize({
  initial,
  min,
  max,
  reverse,
}: {
  initial: number
  min: number
  max: number
  reverse?: boolean
}) {
  const [size, setSize] = React.useState(initial)
  const clamp = (n: number) => Math.min(max, Math.max(min, n))
  const start = React.useRef({ x: 0, size: initial })
  const dir = reverse ? -1 : 1
  return {
    size,
    handle: {
      role: 'separator',
      'aria-orientation': 'vertical' as const,
      'aria-valuenow': size,
      'aria-valuemin': min,
      'aria-valuemax': max,
      tabIndex: 0,
      onDoubleClick: () => setSize(initial),
      onKeyDown: (e: React.KeyboardEvent) => {
        if (e.key !== 'ArrowLeft' && e.key !== 'ArrowRight') return
        e.preventDefault()
        setSize((s) => clamp(s + (e.key === 'ArrowRight' ? 16 : -16) * dir))
      },
      onPointerDown: (e: React.PointerEvent<HTMLDivElement>) => {
        e.preventDefault()
        e.currentTarget.setPointerCapture?.(e.pointerId)
        start.current = { x: e.clientX, size }
      },
      onPointerMove: (e: React.PointerEvent<HTMLDivElement>) => {
        if (!e.currentTarget.hasPointerCapture?.(e.pointerId)) return
        setSize(clamp(start.current.size + (e.clientX - start.current.x) * dir))
      },
    },
  }
}
