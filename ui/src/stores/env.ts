import { create } from 'zustand'
import { createJSONStorage, persist } from 'zustand/middleware'
import { storage } from '@/lib/storage'
import { useAuthStore } from './auth'

const useChosen = create<{ id: string }>()(
  persist(() => ({ id: '' }), { name: 'env', storage: createJSONStorage(() => storage.raw) }),
)

export const chooseEnv = (id: string) => useChosen.setState({ id })

/** 正在看哪个环境，记在浏览器里；记的那个没了就用第一个 */
export function useEnv(): string {
  const chosen = useChosen((s) => s.id)
  const envs = useAuthStore((s) => s.me?.envs)
  return envs?.some((e) => e.id === chosen) ? chosen : (envs?.[0]?.id ?? '')
}
