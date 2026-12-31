import type { TemplateParam } from '@/api/schema'
import { msg } from '@/i18n'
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
    </ParameterSource>
  )
}
