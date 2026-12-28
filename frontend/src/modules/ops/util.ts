// 运维作业纯辅助函数：绝对路径校验、文件权限模式解析、脚本语言映射（零 UI 依赖）。
import type { CodeLanguage } from '@/domain/Code/Code'

/** 与节点约定一致。提交前把路径两端的空白去掉。 */
export function isValidAbsolutePath(raw: string): boolean {
  const path = raw.trim()
  return (
    path.startsWith('/') &&
    new TextEncoder().encode(path).length <= 1024 &&
    !/[\\\p{Cc}]/u.test(path) &&
    path
      .slice(1)
      .split('/')
      .every((part) => !!part && part !== '.' && part !== '..')
  )
}

/** 把八进制字符串（如 0644 / 755）转换为整数权限值。 */
export function parseOctalMode(raw: string, fallback = 0o644): number {
  const s = raw.trim()
  if (!/^[0-7]{3,4}$/.test(s)) return fallback
  return Number.parseInt(s, 8)
}

/** 将后端脚本类型映射为 CodeEditor 语言标识（仅限 shell / python）。 */
export function scriptCodeLanguage(type?: string): CodeLanguage {
  const t = (type ?? '').toLowerCase()
  if (t.includes('py')) return 'python'
  return 'shell'
}
