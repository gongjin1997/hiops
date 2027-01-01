// 选本环境的执行账号，值是主机上的用户名。所有要填执行账号的地方都用它。
import type { AccountCandidateItem } from '@/api/schema'

import { msg } from '@/i18n'
import { useNavigation } from '@/lib/auth'
import { readAccountCandidates, accountLabel, accountAccessError } from './candidates'
import { RemoteSelect, type RemoteSelectSingleProps } from '@/kit'

const T = msg.ops.accountChoice

type Props = Pick<
  RemoteSelectSingleProps<AccountCandidateItem>,
  | 'id'
  | 'value'
  | 'onChange'
  | 'disabled'
  | 'clearable'
  | 'itemDisabled'
  | 'emptyHint'
  | 'onLoad'
  | 'labels'
> & {
  env: string
  label?: string
  placeholder?: string
  invalid?: boolean
}

export function AccountSelect({ env, label, placeholder, invalid, emptyHint, ...rest }: Props) {
  const { data, error } = useNavigation(env)
  const allowed =
    !error &&
    (data?.environmentId === undefined || data.environmentId === env) &&
    data?.permissions?.includes('ops.record:read') === true
  return (
    <RemoteSelect<AccountCandidateItem>
      key={JSON.stringify([env, allowed])}
      aria-label={label ?? msg.apps.editor.steps.fields.execUser}
      aria-invalid={invalid}
      placeholder={placeholder ?? T.placeholder}
      queryKey={[env, 'ops', 'accounts', 'candidates']}
      fetchPage={(q, cursor, signal) => readAccountCandidates(env, q, cursor, signal)}
      itemLabel={accountLabel}
      deniedText={accountAccessError}
      blockedText={allowed ? undefined : T.denied}
      texts={{ noMatch: T.noMatch, failed: T.failed }}
      emptyHint={emptyHint ?? T.empty}
      {...rest}
    />
  )
}
