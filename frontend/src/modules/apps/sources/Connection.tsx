import type { TemplateParam } from '@/api/schema'
import { msg } from '@/i18n'
import { RegisterConnection } from '@/domain/DatabaseSelect/RegisterConnection'
import { DatabaseSelect } from '@/domain/DatabaseSelect/DatabaseSelect'
import { ParameterSource } from '../scripts/ParameterSource'
import { templateSources } from '../stepInputs'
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
  return (
    <ParameterSource
      name={msg.apps.components.connection}
      sources={params && templateSources(params, 'string')}
      value={value}
      disabled={disabled}
      invalid={invalid}
      onChange={onSelect}
    >
      <div className="flex min-w-0 flex-1 items-center gap-2">
        <div className="min-w-0 flex-1">
          <DatabaseSelect
            aria-label={msg.apps.components.connection}
            aria-invalid={invalid}
            env={env}
            disabled={disabled}
            value={value}
            onChange={(name) => {
              if (name) onSelect(name)
            }}
          />
        </div>
        {!disabled && <RegisterConnection env={env} onCreated={onSelect} />}
      </div>
    </ParameterSource>
  )
}
