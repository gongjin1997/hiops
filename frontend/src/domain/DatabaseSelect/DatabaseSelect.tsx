import type { CandidateListResponse, CandidateItem } from '@/api/schema'
import { RemoteSelect, type RemoteSelectSingleProps } from '@/kit'
import { usePermissions } from '@/lib/auth'
import { envApi } from '@/lib/env'
import { api, enc } from '@/lib/request/client'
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
  const canRegister = usePermissions(env).all('env.settings:read', 'env.settings:write')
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
      emptyHint={
        <>
          {L.noConnection}
          {canRegister && (
            <a
              href={`/console/admin/environments/${enc(env)}/database-connections`}
              target="_blank"
              rel="noopener noreferrer"
              title={L.newTab}
            >
              {L.register}
            </a>
          )}
        </>
      }
      value={value || undefined}
      onChange={(name) => {
        if (name) onChange?.(name)
      }}
    />
  )
}
