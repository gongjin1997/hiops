import type { CandidateListResponse, TemplateParam } from '@/api/schema'

import { msg } from '@/i18n'
import { usePermissions } from '@/lib/auth'
import { envApi } from '@/lib/env'
import { api, enc } from '@/lib/request/client'
import { ParameterSource } from '../scripts/ParameterSource'
import { templateSources } from '../stepInputs'
import L from './messages.json'
import { RemoteSelect } from '@/kit'

/** 选本环境登记的数据库连接，值是连接名称。 */
export function Connection({
  env,
  value,
  params,
  disabled,
  invalid,
  onSelect,
}: {
  env: string
  value: string
  params?: TemplateParam[]
  disabled?: boolean
  invalid?: boolean
  onSelect: (name: string) => void
}) {
  const canRegister = usePermissions(env).all('env.settings:read', 'env.settings:write')
  return (
    <ParameterSource
      name={msg.apps.components.connection}
      sources={params && templateSources(params, 'string')}
      value={value}
      disabled={disabled}
      invalid={invalid}
      onChange={onSelect}
    >
      <RemoteSelect
        aria-label={msg.apps.components.connection}
        aria-invalid={invalid}
        placeholder={L.connection}
        clearable={false}
        disabled={disabled}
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
          if (name) onSelect(name)
        }}
      />
    </ParameterSource>
  )
}
