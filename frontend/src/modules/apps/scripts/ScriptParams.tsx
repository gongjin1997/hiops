// 已登记脚本的参数：登记了几个就列几个输入框。脚本改过后多出来的旧参数也列出来，移除后才能保存。
import { useId } from 'react'
import { Trash2 } from 'lucide-react'
import L from './messages.json'
import { Field, Hint, IconButton, Input, Select, Textarea } from '@/kit'

export function ScriptParams({
  rules,
  values,
  sources,
  path,
  disabled,
  errorOf,
  onChange,
}: {
  /** 参数名和登记的格式；没读到登记时不传，只显示已填的值 */
  rules?: Record<string, string>
  values: Record<string, string>
  /** 模板和整栈命令可选的单个引用。 */
  sources?: { value: string; label: string }[]
  /** 服务端报错时的字段路径前缀，后面接参数名 */
  path: string
  disabled?: boolean
  errorOf: (path: string) => string | undefined
  onChange: (values: Record<string, string>) => void
}) {
  const id = useId()
  const names = Object.keys(rules ?? values).sort()
  const extra = rules ? Object.keys(values).filter((key) => !Object.hasOwn(rules, key)) : []
  if (!names.length && !extra.length) return rules ? <Hint>{L.none}</Hint> : null
  return (
    <div className="grid grid-cols-12 gap-x-6 gap-y-5">
      {names.map((key) => {
        const value = Object.hasOwn(values, key) ? values[key] : ''
        const error = errorOf(path + '.' + key)
        const update = (next: string) => onChange({ ...blankParams(rules), ...values, [key]: next })
        const selected = sources?.find((s) => s.value === value)
        const control = id + '-' + key
        return (
          <div key={key} className="col-span-12 min-w-0 lg:col-span-6">
            <Field
              label={key}
              htmlFor={sources ? control : undefined}
              data-field={path + '.' + key}
              error={error}
              help={rules && L.format.replace('{rule}', rules[key])}
            >
              {sources && (
                <Select
                  id={selected ? control : undefined}
                  aria-label={L.source.replace('{name}', key)}
                  disabled={disabled || !rules}
                  aria-invalid={!!selected && !!error}
                  options={[{ value: 'fixed', label: L.fixed }, ...sources]}
                  value={selected?.value ?? 'fixed'}
                  onChange={(next) => update(next === 'fixed' ? '' : next)}
                />
              )}
              {!selected && (
                <Textarea
                  id={sources ? control : undefined}
                  aria-label={key}
                  aria-invalid={!!error}
                  autoResize={{ minRows: 1, maxRows: 4 }}
                  readOnly={disabled || !rules}
                  value={value}
                  onChange={(e) => update(e.target.value)}
                />
              )}
            </Field>
          </div>
        )
      })}
      {extra.map((key) => (
        <div key={key} className="col-span-12 min-w-0 lg:col-span-6">
          <Field label={key} data-field={path + '.' + key} error={L.undeclared}>
            <div className="flex items-center gap-2">
              <Input readOnly aria-label={key} aria-invalid value={values[key]} />
              {!disabled && (
                <IconButton
                  danger
                  label={L.remove.replace('{name}', key)}
                  icon={<Trash2 />}
                  onClick={() => {
                    const next = { ...values }
                    delete next[key]
                    onChange(next)
                  }}
                />
              )}
            </div>
          </Field>
        </div>
      ))}
    </div>
  )
}

/** 换脚本时登记了几个参数就有几个键，同名的沿用原来的值。命令和检查要求每个参数都给值，空文本也算。 */
export const blankParams = (
  rules: Record<string, string> = {},
  values: Record<string, string> = {},
) =>
  Object.fromEntries(
    Object.keys(rules).map((key) => [key, Object.hasOwn(values, key) ? values[key] : '']),
  )
