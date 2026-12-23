import { http } from '@/lib/http'
import type { Me, User } from '@/types/api'

export interface Meta {
  /** 现场名称，显示在登录页 */
  site: string
  /** 初始密码放在哪个文件里，只有第一次登录前才有 */
  passwordFile?: string
}

export const authApi = {
  meta: (signal?: AbortSignal) => http.get<Meta>('/meta', undefined, { signal }),
  login: (data: { username: string; password: string }) =>
    http.post<User>('/login', data, { silent: true, anonymous: true }),
  logout: () => http.post('/logout', undefined, { silent: true }),
  me: () => http.get<Me>('/me'),
  changePassword: (data: { old: string; password: string }) =>
    http.post('/me/password', data, { silent: true }),
}
