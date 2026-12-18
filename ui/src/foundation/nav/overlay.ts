// 盖在页面上的地址：有地址的对话框和抽屉（DESIGN.md 5.14）。
// 从页面上打开时，把当时的地址记作“来处”：盖层下面继续显示来处的页面，关闭就后退，来处的筛选、页码和滚动都不丢。
// 直接打开地址（刷新新标签、收藏、分享）的没有来处：盖层下面是这个地址默认的那一页，关闭时换成那一页。
import { useCallback } from "react";
import { useLocation, useNavigate, type Location, type To } from "react-router";

interface OverlayState {
  background?: Location;
}

function backgroundOf(location: Location): Location | undefined {
  const state = location.state as OverlayState | null;
  return state && typeof state === "object" && state.background ? state.background : undefined;
}

/** 打开盖层：to 是盖层自己的地址，当前地址记作来处。 */
export function useOpenOverlay() {
  const navigate = useNavigate();
  const location = useLocation();
  return useCallback(
    (to: To) => void navigate(to, { state: { background: location } satisfies OverlayState }),
    [navigate, location],
  );
}

/** 关闭盖层：有来处就后退；没有来处就把地址换成 fallback（盖层下面默认的那一页）。 */
export function useCloseOverlay(fallback: string) {
  const navigate = useNavigate();
  const from = backgroundOf(useLocation());
  return useCallback(() => {
    if (from) void navigate(-1);
    else void navigate(fallback, { replace: true });
  }, [from, fallback, navigate]);
}

/**
 * 路由表用：盖层的来处。有来处时主路由按来处匹配（`<Routes location={background}>`），
 * 盖层另起一组路由渲染；没有来处时盖层地址自己的路由同时渲染默认的那一页和盖层。
 */
export function useOverlayBackground(): Location | undefined {
  return backgroundOf(useLocation());
}
