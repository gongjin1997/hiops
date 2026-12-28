// 选本环境的执行账号，值是主机上的用户名。所有要填执行账号的地方都用它。
import type { AccountCandidateItem, AccountCandidateListResponse } from '@/api/schema'

import { msg } from '@/i18n'
import { usePermissions } from '@/lib/auth'
import { envApi } from '@/lib/env'
import { api } from '@/lib/request/client'
import { RemoteSelect, type RemoteSelectSingleProps } from '@/kit'

const T = msg.ops.accountChoice

type Props = Pick<
  RemoteSelectSingleProps<AccountCandidateItem>,
  'id' | 'value' | 'onChange' | 'disabled' | 'clearable' | 'itemDisabled' | 'emptyHint' | 'onLoad'
> & {
  env: string
  label?: string
  placeholder?: string
  invalid?: boolean
}

export function AccountSelect({ env, label, placeholder, invalid, emptyHint, ...rest }: Props) {
  const allowed = usePermissions(env).has('ops.record:read')
  return (
    <RemoteSelect<AccountCandidateItem>
      aria-label={label ?? msg.apps.editor.steps.fields.execUser}
      aria-invalid={invalid}
      placeholder={placeholder ?? T.placeholder}
      queryKey={[env, 'ops', 'account-candidates']}
      fetchPage={(q, cursor, signal) =>
        api.get<AccountCandidateListResponse>(envApi(env, '/ops/accounts/candidates'), {
          query: { q, limit: 20, cursor },
          signal,
        })
      }
      itemLabel={({ id, name }) => (name && name !== id ? `${name} (${id})` : id)}
      blockedText={allowed ? undefined : T.denied}
      texts={{ noMatch: T.noMatch, failed: T.failed }}
      emptyHint={emptyHint ?? T.empty}
      {...rest}
    />
  )
}
