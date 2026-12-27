import { candidates as T } from '@/i18n/zh-CN/features/candidates'
import { usePermissions } from '@/lib/auth'
import { Form, RemoteSelect } from '@/kit'
import { accessError, readApplications, type Selection } from './api'

/** 表单里的应用下拉：从环境的应用清单里搜索选择。 */
export function ApplicationSelect({ env }: { env: string }) {
  const perms = usePermissions(env)
  const forbidden = !perms.loading && !perms.has('env.settings:read')
  return (
    <Form.Item
      name="application"
      label={T.application}
      extra={forbidden ? T.forbidden : undefined}
      rules={[{ required: true, message: forbidden ? T.forbidden : T.choose }]}
    >
      <Field key={env} env={env} disabled={perms.loading || forbidden || undefined} />
    </Form.Item>
  )
}

// 底座的远程下拉，只管把选中项连同环境一起交给表单。
// id 由 Form.Item 传入，标签靠它关联到输入框。
function Field({
  env,
  id,
  value,
  onChange,
  disabled,
}: {
  env: string
  id?: string
  value?: Selection
  onChange?: (next?: Selection) => void
  disabled?: boolean
}) {
  const current = value?.env === env ? value : undefined
  return (
    <RemoteSelect
      id={id}
      queryKey={[env, 'candidates', 'application']}
      fetchPage={(q, cursor, signal) => readApplications(env, q, cursor, signal)}
      deniedText={accessError}
      disabled={disabled}
      placeholder={T.placeholder}
      value={current?.id}
      labels={current ? { [current.id]: current.name } : undefined}
      onChange={(id, item) =>
        onChange?.(id && item ? { env, id: item.id, name: item.name ?? item.id } : undefined)
      }
    />
  )
}
