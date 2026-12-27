import * as React from 'react'
import { useLocation, useNavigate, type Location, type To } from '@/lib/router'

/*
 * 有地址的对话框和抽屉。从页面上打开时把当时的地址记作“来处”：下面继续显示来处的页面，关闭就后退，
 * 来处的筛选、页码和滚动都不丢。直接打开地址的没有来处，关闭时换成这个地址默认的那一页。
 */

function backgroundOf(location: Location): Location | undefined {
  const state = location.state as { background?: Location } | null
  return state && typeof state === 'object' && state.background ? state.background : undefined
}

/** 打开盖层：to 是盖层自己的地址，当前地址记作来处。 */
export function useOpenOverlay() {
  const navigate = useNavigate()
  const location = useLocation()
  return React.useCallback(
    (to: To) => void navigate(to, { state: { background: location } }),
    [navigate, location],
  )
}

/** 关闭盖层：有来处就后退，没有就换成 fallback。 */
export function useCloseOverlay(fallback: string) {
  const navigate = useNavigate()
  const from = backgroundOf(useLocation())
  return React.useCallback(() => {
    if (from) void navigate(-1)
    else void navigate(fallback, { replace: true })
  }, [from, fallback, navigate])
}

/** 路由表用：盖层的来处。有来处时主路由按来处匹配，盖层另起一组路由渲染。 */
export function useOverlayBackground(): Location | undefined {
  return backgroundOf(useLocation())
}
