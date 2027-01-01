import type { ReactNode } from 'react'
import { Select } from '@/kit'
import L from './messages.json'

export type ParameterOption = { value: string; label: string }

/** 选择固定值或引用，切回固定值时不把引用当作字面值提交。 */
export function ParameterSource({
  name,
  sources,
  value,
  disabled,
  invalid,
  id,
  onChange,
  children,
}: {
  name: string
  sources?: ParameterOption[]
  value: string
  disabled?: boolean
  invalid?: boolean
  id?: string
  onChange: (value: string) => void
  children: ReactNode
}) {
  if (!sources?.length) return children
  const selected = sources.some((s) => s.value === value)
  return (
    <>
      <Select
        id={selected ? id : undefined}
        aria-label={L.source.replace('{name}', name)}
        disabled={disabled}
        aria-invalid={selected && invalid}
        options={[{ value: 'fixed', label: L.fixed }, ...sources]}
        value={selected ? value : 'fixed'}
        onChange={(next) => onChange(next === 'fixed' ? '' : next)}
      />
      {!selected && children}
    </>
  )
}
