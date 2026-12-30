import { size, type Row } from '@/domain/Scripts/declarations'
import { textIssue, type Problem } from './model'
import styles from './fields.module.css'
import L from './messages.json'
import { Field, Hint, Notice, SectionTitle, Textarea } from '@/kit'

export function ParameterFields({
  fields,
  values,
  problem,
  busy,
  change,
}: {
  fields: Row[]
  values: ReadonlyMap<string, string>
  problem: Problem
  busy: boolean
  change: (key: string, value: string) => void
}) {
  return (
    <div className="flex flex-col gap-3">
      <SectionTitle>{L.title}</SectionTitle>
      <Hint>{L.hint}</Hint>
      {problem.message && <Notice type="error">{problem.message}</Notice>}
      {fields.map(({ name, expression }) => {
        const value = values.get(name) ?? ''
        const error =
          textIssue(value) ?? (problem.fields?.includes('params.' + name) ? L.field : undefined)
        return (
          <Field key={name} label={name} error={error}>
            <Textarea
              aria-label={name}
              autoComplete="off"
              spellCheck={false}
              autoResize={{ minRows: 1, maxRows: 5 }}
              disabled={busy}
              value={value}
              aria-invalid={!!error}
              onChange={(event) => change(name, event.target.value)}
            />
            <div className="flex flex-wrap items-center justify-between gap-2">
              <code className={styles.expression}>{expression}</code>
              <Hint>
                {size(value)} / 2048 {L.unit}
              </Hint>
            </div>
          </Field>
        )
      })}
    </div>
  )
}
