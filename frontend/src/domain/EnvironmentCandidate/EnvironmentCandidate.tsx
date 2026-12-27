import { candidates as T } from '@/i18n/zh-CN/features/candidates'
import { usePermissions } from '@/lib/auth'
import { Form, RemoteSelect } from '@/kit'
import { accessError, readCandidates, type CandidateField, type Selection } from './api'

type Props = { env: string; field: CandidateField }

export function EnvironmentCandidate({ env, field }: Props) {
  const perms = usePermissions(env)
  const forbidden = !perms.loading && !perms.has('env.settings:read')
  const label = T[field]
  return (
    <Form.Item
      name={field}
      label={label}
      extra={forbidden ? T.forbidden : undefined}
      rules={[{ required: true, message: forbidden ? T.forbidden : T.choose(label) }]}
    >
      <CandidateSelect
        key={env}
        env={env}
        field={field}
        disabled={perms.loading || forbidden || undefined}
      />
    </Form.Item>
  )
}

// 环境里的应用、部署目标：底座的远程下拉，只管把选中项连同环境一起交给表单。
// id 由 Form.Item 传入，标签靠它关联到输入框。
function CandidateSelect({
  env,
  field,
  id,
  value,
  onChange,
  disabled,
}: Props & {
  id?: string
  value?: Selection
  onChange?: (next?: Selection) => void
  disabled?: boolean
}) {
  const current = value?.env === env ? value : undefined
  return (
    <RemoteSelect
      id={id}
      queryKey={[env, 'candidates', field]}
      fetchPage={(q, cursor, signal) => readCandidates(env, field, q, cursor, signal)}
      deniedText={accessError}
      disabled={disabled}
      placeholder={T.placeholder(T[field])}
      value={current?.id}
      labels={current ? { [current.id]: current.name } : undefined}
      onChange={(id, item) =>
        onChange?.(id && item ? { env, id: item.id, name: item.name ?? item.id } : undefined)
      }
    />
  )
}
