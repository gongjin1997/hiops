import { appConfig } from '@/config/app'

/**
 * 安全的本地存储：
 * - 自动加前缀，避免同域名下多个系统互相覆盖
 * - 沙箱 iframe / 隐私模式下 localStorage 可能不可用或抛异常，这里会退回内存存储
 */
const memory = new Map<string, string>()

function backend(kind: 'local' | 'session'): Storage | null {
  try {
    const s = kind === 'local' ? window.localStorage : window.sessionStorage
    const probe = `${appConfig.storagePrefix}__probe`
    s.setItem(probe, '1')
    s.removeItem(probe)
    return s
  } catch {
    return null
  }
}

function create(kind: 'local' | 'session') {
  let store: Storage | null | undefined
  const s = () => (store === undefined ? (store = backend(kind)) : store)
  const key = (k: string) => appConfig.storagePrefix + k

  return {
    get<T>(k: string, fallback: T): T {
      try {
        const raw = s() ? s()!.getItem(key(k)) : (memory.get(key(k)) ?? null)
        return raw === null ? fallback : (JSON.parse(raw) as T)
      } catch {
        return fallback
      }
    },
    set(k: string, value: unknown) {
      const raw = JSON.stringify(value)
      try {
        if (s()) s()!.setItem(key(k), raw)
        else memory.set(key(k), raw)
      } catch {
        memory.set(key(k), raw)
      }
    },
    remove(k: string) {
      try {
        s()?.removeItem(key(k))
      } catch {
        /* ignore */
      }
      memory.delete(key(k))
    },
    /** 给 zustand persist 用的原始字符串接口 */
    raw: {
      getItem: (k: string) => {
        try {
          return s() ? s()!.getItem(key(k)) : (memory.get(key(k)) ?? null)
        } catch {
          return memory.get(key(k)) ?? null
        }
      },
      setItem: (k: string, v: string) => {
        try {
          if (s()) s()!.setItem(key(k), v)
          else memory.set(key(k), v)
        } catch {
          memory.set(key(k), v)
        }
      },
      removeItem: (k: string) => {
        try {
          s()?.removeItem(key(k))
        } catch {
          /* ignore */
        }
        memory.delete(key(k))
      },
    },
  }
}

export const storage = create('local')
export const sessionStore = create('session')
