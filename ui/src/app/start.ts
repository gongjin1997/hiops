import { appConfig } from '@/config/app'
import { setupAuth } from '@/modules/auth/session'
import { router } from './router'

/** 用着用着登录过期：去登录页，带上当前地址，登录后回来 */
export const watchSession = () =>
  setupAuth(() => {
    const { href, pathname } = router.state.location
    if (pathname === appConfig.loginPath) return
    void router.navigate({ to: appConfig.loginPath, search: { redirect: href }, replace: true })
  })
