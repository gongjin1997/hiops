import { configureHttp } from '@/lib/http'
import { queryClient } from '@/lib/query'
import { useAuthStore } from '@/stores/auth'
import { authApi } from './api'

let pending: Promise<void> | null = null

/** 读当前用户、设置和环境（同一时间只请求一次）。改了设置、环境以后用 force 再读一遍 */
export function loadSession(force = false) {
  if (useAuthStore.getState().me && !force) return Promise.resolve()
  pending ??= authApi
    .me()
    .then((me) => useAuthStore.getState().setMe(me))
    .finally(() => {
      pending = null
    })
  return pending
}

/** 退出登录：通知后端、清理本地登录态和接口缓存 */
export async function logout() {
  try {
    await authApi.logout()
  } catch {
    /* 退出失败也清理本地状态 */
  }
  useAuthStore.getState().clear()
  queryClient.clear()
}

/** 把登录态接入 http 客户端。登录过期时清掉本地状态，跳到哪里由路由层决定 */
export function setupAuth(onUnauthorized: () => void) {
  configureHttp({
    getEpoch: () => useAuthStore.getState().epoch,
    onUnauthorized: () => {
      if (!useAuthStore.getState().me) return
      useAuthStore.getState().clear()
      queryClient.clear()
      onUnauthorized()
    },
  })
}
