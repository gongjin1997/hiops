// 配置管理分组内部的小工具：权限、删除确认的级别、代码语言。
import { useCallback, type ReactNode } from 'react'
import { msg } from '@/i18n'
import { usePermissions } from '@/lib/auth'
import { normalizeEnvClass, useCurrentEnvironment, useRequiredEnvId } from '@/lib/env'
import { useConfirm } from '@/kit'

export { compact, languageOf, parseKeyValueLines, type ParsedKV } from './kv'

/** 当前环境与本人在其中的权限项。 */
export function useEnvAccess() {
  const env = useRequiredEnvId()
  const perms = usePermissions(env)
  return { env, can: (perm: string) => perms.has(perm), loading: perms.loading }
}

/**
 * 删除确认（DESIGN.md「危险操作与生产确认」）：非生产环境的单个对象是普通确认（确认框写明对象和后果）；
 * 生产环境里的业务对象要输入名称确认。
 */
export function useDeleteConfirm() {
  const confirm = useConfirm()
  const { env } = useCurrentEnvironment()
  const production = normalizeEnvClass(env?.class) === 'production'
  return useCallback(
    (o: {
      title: ReactNode
      content: ReactNode
      name: string
      okText: ReactNode
      onOk: () => Promise<unknown>
    }) =>
      confirm({
        title: o.title,
        content: o.content,
        okText: o.okText,
        danger: true,
        typeToConfirm: production ? o.name : undefined,
        onOk: o.onOk,
      }),
    [confirm, production],
  )
}

// Secret 由服务端投影为脱敏标记。前端阻止直接回写，完整 YAML 仍由保存接口校验。
export function containsMask(content: string) {
  const mask = msg.config.files.manifests.mask
  return content.trim() === mask || (content.includes('Secret') && content.includes(mask))
}
