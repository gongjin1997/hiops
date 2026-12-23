import { clsx, type ClassValue } from 'clsx'
import { extendTailwindMerge } from 'tailwind-merge'

// 告诉 tailwind-merge 工程里自定义的字号（tailwind.config.ts 的 fontSize），
// 否则 text-13 会被当成文字颜色，和 text-foreground 之类互相覆盖，字号悄悄失效
// 同理登记自定义阴影和间距，避免和同类的类名互相覆盖时判断错
const twMerge = extendTailwindMerge({
  extend: {
    classGroups: {
      'font-size': [{ text: ['2xs', '13'] }],
      shadow: [{ shadow: ['card', 'pop', 'sheet'] }],
    },
    theme: { spacing: ['sidebar', 'sidebar-collapsed'] },
  },
})

/** 合并 className，后面的 Tailwind 类会覆盖前面冲突的类 */
export function cn(...inputs: ClassValue[]) {
  return twMerge(clsx(inputs))
}

let counter = 0
/** 生成唯一 id（不依赖 crypto.randomUUID，兼容 Chrome 88） */
export function uid(prefix = '') {
  counter = (counter + 1) % 1_000_000
  return `${prefix}${Date.now().toString(36)}${Math.random().toString(36).slice(2, 8)}${counter.toString(36)}`
}

/** 深拷贝纯数据（不依赖 structuredClone） */
export function deepClone<T>(value: T): T {
  if (value === null || typeof value !== 'object') return value
  if (value instanceof Date) return new Date(value.getTime()) as T
  if (Array.isArray(value)) return value.map((v) => deepClone(v)) as T
  const out: Record<string, unknown> = {}
  for (const key of Object.keys(value as object)) {
    out[key] = deepClone((value as Record<string, unknown>)[key])
  }
  return out as T
}

export function sleep(ms: number) {
  return new Promise<void>((resolve) => setTimeout(resolve, ms))
}

export function pick<T extends object, K extends keyof T>(obj: T, keys: readonly K[]): Pick<T, K> {
  const out = {} as Pick<T, K>
  for (const k of keys) if (k in obj) out[k] = obj[k]
  return out
}

export function omit<T extends object, K extends keyof T>(obj: T, keys: readonly K[]): Omit<T, K> {
  const out = { ...obj }
  for (const k of keys) delete out[k]
  return out
}

/** 去掉值为 undefined / null / '' 的字段，常用于构造查询参数 */
export function compact<T extends Record<string, unknown>>(obj: T): Partial<T> {
  const out: Partial<T> = {}
  for (const [k, v] of Object.entries(obj)) {
    if (v === undefined || v === null || v === '') continue
    if (Array.isArray(v) && v.length === 0) continue
    out[k as keyof T] = v as T[keyof T]
  }
  return out
}

export function isEmpty(value: unknown) {
  if (value === null || value === undefined || value === '') return true
  if (Array.isArray(value)) return value.length === 0
  if (typeof value === 'object') return Object.keys(value as object).length === 0
  return false
}

/** 取对象里按点号分隔的路径，例如 get(row, 'owner.name') */
export function get(obj: unknown, path: string): unknown {
  return path.split('.').reduce<unknown>((acc, key) => {
    if (acc === null || acc === undefined) return undefined
    return (acc as Record<string, unknown>)[key]
  }, obj)
}

/** 取姓名的首字，用于头像占位 */
export function initials(name?: string | null) {
  if (!name) return '?'
  const trimmed = name.trim()
  // 中文姓名取名字（后两个字）；超过 3 个字的多半不是人名（如“系统管理员”），取前两个字
  if (/^[\u4e00-\u9fa5]/.test(trimmed))
    return trimmed.length > 3 ? trimmed.slice(0, 2) : trimmed.slice(-2)
  const parts = trimmed.split(/\s+/)
  return (parts[0][0] + (parts[1]?.[0] ?? '')).toUpperCase()
}
