import { queryOptions } from '@tanstack/react-query'
import { http } from '@/lib/http'
import type { Env, Role, Settings, User } from '@/types/api'

export const usersQuery = () =>
  queryOptions({
    queryKey: ['users'],
    queryFn: ({ signal }) => http.get<User[]>('/users', undefined, { signal }),
  })

export const settingsApi = {
  save: (v: Settings) => http.put('/settings', v),
  addEnv: (name: string) => http.post<Env>('/envs', { name }),
  renameEnv: (id: string, name: string) => http.put<Env>(`/envs/${id}`, { name }),
  removeEnv: (id: string) => http.delete(`/envs/${id}`),
  addUser: (v: { username: string; name: string; role: Role }) =>
    http.post<{ password: string }>('/users', v),
  updateUser: (id: number, v: { name: string; role: Role; disabled: boolean }) =>
    http.put(`/users/${id}`, v),
  resetUser: (id: number) => http.post<{ password: string }>(`/users/${id}/reset`),
}
