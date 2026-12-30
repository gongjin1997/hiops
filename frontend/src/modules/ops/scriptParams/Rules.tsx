import { useRef } from 'react'

import { Plus, Trash2 } from 'lucide-react'
import { issues, maximum, size, type Row } from '@/domain/Scripts/declarations'
import L from './messages.json'
import {
  Button,
  DataTable,
  Field,
  Hint,
  IconButton,
  Input,
  LOADED,
  SectionTitle,
  Textarea,
} from '@/kit'

export function Rules({
  rows,
  change,
  tried,
  busy,
}: {
  rows: Row[]
  change: (next: Row[]) => void
  tried: boolean
  busy: boolean
}) {
  const id = useRef(rows.length)
  const errors = issues(rows)
  const patch = (item: Row, update: Partial<Row>) =>
    change(rows.map((row) => (row === item ? { ...row, ...update } : row)))
  return (
    <div className="flex flex-col gap-2">
      <SectionTitle
        extra={
          <div className="flex flex-wrap items-center gap-2">
            <Hint>
              {rows.length} / {maximum}
            </Hint>
            <Button
              variant="outline"
              size="sm"
              disabled={busy || rows.length >= maximum}
              onClick={() => change([...rows, { id: id.current++, name: '', expression: '' }])}
            >
              <Plus />
              {L.add}
            </Button>
          </div>
        }
      >
        {L.title}
      </SectionTitle>
      <Hint>
        {rows.length >= maximum && L.maximum}
        {L.hint}
      </Hint>
      {!!rows.length && (
        <DataTable<Row>
          variant="inset"
          noFoot
          density="compact"
          ariaLabel={L.title}
          query={LOADED}
          data={rows}
          rowKey={(row) => String(row.id)}
          empty={{ title: L.hint }}
          columns={[
            {
              key: 'name',
              title: L.name,
              width: 220,
              render: (_, row) => {
                const i = rows.indexOf(row)
                const nameError = (tried || row.name) && errors[i].name
                return (
                  <Field error={nameError || undefined}>
                    <Input
                      aria-label={L.name + ' ' + (i + 1)}
                      value={row.name}
                      autoComplete="off"
                      disabled={busy}
                      onChange={(e) => patch(row, { name: e.target.value })}
                    />
                  </Field>
                )
              },
            },
            {
              key: 'rule',
              title: L.rule,
              render: (_, row) => {
                const i = rows.indexOf(row)
                const exprError = (tried || row.expression) && errors[i].expression
                return (
                  <Field
                    error={exprError || undefined}
                    help={`${size(row.expression)} / 256 ${L.unit}`}
                  >
                    <Textarea
                      aria-label={L.rule + ' ' + (i + 1)}
                      autoResize={{ minRows: 1, maxRows: 4 }}
                      spellCheck={false}
                      disabled={busy}
                      value={row.expression}
                      onChange={(e) => patch(row, { expression: e.target.value })}
                    />
                  </Field>
                )
              },
            },
            {
              key: 'ops',
              title: '',
              width: 56,
              render: (_, row) => (
                <IconButton
                  danger
                  label={L.remove + ' ' + (rows.indexOf(row) + 1)}
                  icon={<Trash2 />}
                  disabled={busy}
                  onClick={() => change(rows.filter((v) => v !== row))}
                />
              ),
            },
          ]}
        />
      )}
    </div>
  )
}
