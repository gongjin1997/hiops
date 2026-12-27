import { vi } from 'vitest'
import { PHONE_QUERY } from '@/lib/compat/useMedia'

/** 复用测试环境的媒体查询接口。用例结束后由 vi.unstubAllGlobals 恢复。 */
export function stubPhone() {
  const match = window.matchMedia.bind(window)
  vi.stubGlobal('matchMedia', (query: string) => ({
    ...match(query),
    matches: query === PHONE_QUERY,
  }))
}
