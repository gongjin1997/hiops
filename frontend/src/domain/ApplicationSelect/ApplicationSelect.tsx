import { candidates as T } from '@/i18n/zh-CN/features/candidates'
import { usePermissions } from '@/lib/auth'
import { Form, RemoteSelect } from '@/kit'
import { accessError, applicationKey, readApplications, type Selection } from './api'

type Binding = {
  label: string
  hint: string
  placeholder: string
  option: (name: string, slug: string) => string
}

/** 表单里的应用下拉：从环境的应用清单里搜索选择。 */
export function ApplicationSelect({ env, binding }: { env: string; binding?: Binding }) {
  const perms = usePermissions(env)
  const forbidden = !perms.loading && !perms.has('env.settings:read')
  return (
    <Form.Item
      name="application"
      label={binding?.label ?? T.application}
      extra={forbidden ? T.forbidden : binding?.hint}
      rules={
        binding ? undefined : [{ required: true, message: forbidden ? T.forbidden : T.choose }]
      }
    >
      <Field
        key={env}
        env={env}
        binding={binding}
        disabled={perms.loading || forbidden || undefined}
      />
    </Form.Item>
  )
}

// 底座的远程下拉，只管把选中项连同环境一起交给表单。
// id 由 Form.Item 传入，标签靠它关联到输入框。
function Field({
  env,
  binding,
  id,
  value,
  onChange,
  disabled,
}: {
  env: string
  binding?: Binding
  id?: string
  value?: Selection
  onChange?: (next?: Selection) => void
  disabled?: boolean
}) {
  const current = value?.env === env ? value : undefined
  return (
    <RemoteSelect
      id={id}
      queryKey={applicationKey(env)}
      fetchPage={(q, cursor, signal) => readApplications(env, q, cursor, signal)}
      deniedText={accessError}
      disabled={disabled}
      placeholder={binding?.placeholder ?? T.placeholder}
      itemLabel={
        binding
          ? (item) =>
              item.name && item.name !== item.id ? binding.option(item.name, item.id) : item.id
          : undefined
      }
      value={current?.id}
      labels={current ? { [current.id]: current.name } : undefined}
      onChange={(id, item) =>
        onChange?.(id && item ? { env, id: item.id, name: item.name ?? item.id } : undefined)
      }
    />
  )
}
