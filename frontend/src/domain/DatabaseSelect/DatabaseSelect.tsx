import type { CandidateListResponse, CandidateItem } from '@/api/schema'
import { RemoteSelect, type RemoteSelectSingleProps } from '@/kit'
import { envApi } from '@/lib/env'
import { api } from '@/lib/request/client'
import L from './messages.json'

type Props = Pick<
  RemoteSelectSingleProps<CandidateItem>,
  | 'id'
  | 'value'
  | 'onChange'
  | 'disabled'
  | 'aria-invalid'
  | 'aria-label'
  | 'aria-describedby'
  | 'aria-required'
  | 'aria-labelledby'
> & { env: string }

/** 连接名只在当前环境有效。部署模板和交付清单都按名称引用。 */
export function DatabaseSelect({ env, value, onChange, ...rest }: Props) {
  return (
    <RemoteSelect<CandidateItem>
      {...rest}
      key={env}
      placeholder={L.connection}
      clearable={false}
      queryKey={[env, 'database-connections', 'names']}
      fetchPage={async (q, cursor, signal) => {
        const page = await api.get<CandidateListResponse>(
          envApi(env, '/database-connections/candidates'),
          { query: { q, limit: 20, cursor }, signal },
        )
        return { ...page, items: page.items.map((c) => ({ ...c, id: c.name })) }
      }}
      emptyHint={L.noConnection}
      value={value || undefined}
      onChange={(name) => {
        if (name) onChange?.(name)
      }}
    />
  )
}
