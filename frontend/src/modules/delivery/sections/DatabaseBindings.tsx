import { useState } from 'react'
import type { DatabasePlan, DatabaseChoice, PlanningService } from '@/api/schema'
import { DatabaseSelect } from '@/domain/DatabaseSelect/DatabaseSelect'
import { msg } from '@/i18n'
import { Form, FormDrawer, Hint, Notice } from '@/kit'
import { errorText, useAction } from '@/lib/query/action'
import { planInvalidations, saveSitePlan } from '../api'
import R from '../planMessages.json'

export type DatabaseDraft = {
  env: string
  product: string
  versionId: string
  projectId?: string
  databases: DatabasePlan[]
}
const P = msg.delivery.params
export function DatabaseBindings({
  draft,
  readOnly,
  services,
  stale,
  close,
}: {
  draft: DatabaseDraft
  readOnly: boolean
  services: PlanningService[]
  stale: boolean
  close: () => void
}) {
  const { env, product, versionId, projectId, databases } = draft
  const [form] = Form.useForm<Record<string, string>>()
  const [changes, setChanges] = useState<DatabaseChoice[]>([])
  const save = useAction(
    (databases: DatabaseChoice[]) =>
      saveSitePlan(env, { product, versionId, projectId, databases }),
    {
      invalidate: planInvalidations(env, product, projectId),
      success: P.saved,
      onSuccess: close,
      errorToast: false,
      form,
      fieldMap: (field) => {
        const i = /^databases\[(\d+)\]\./.exec(field)?.[1]
        if (!i) return
        const row = databases.findIndex((d) => d.name === changes[Number(i)]?.name)
        return row >= 0 ? 'db' + row : undefined
      },
    },
  )
  const used = new Map<string, string[]>()
  for (const s of services) {
    if (!s.connection) continue
    const names = used.get(s.connection) ?? []
    names.push(s.name)
    used.set(s.connection, names)
  }
  return (
    <FormDrawer
      open
      size={480}
      title={msg.apps.components.connection}
      readOnly={readOnly}
      onClose={close}
      dirty={changes.length > 0}
      submitting={save.isPending}
      submitDisabled={stale || !changes.length}
      error={stale ? R.stale : save.error ? errorText(save.error) : undefined}
      onSubmit={() => {
        if (!stale && !readOnly && !save.isPending && changes.length) save.mutate(changes)
      }}
    >
      <Form
        form={form}
        initialValues={Object.fromEntries(
          databases.map((d, i) => ['db' + i, d.registered ? d.connection : undefined]),
        )}
        disabled={stale || save.isPending}
        onValuesChange={(_, values) => {
          setChanges(
            databases.flatMap(({ name, connection, registered, revision }, i) => {
              const next = values['db' + i]
              return next && (!registered || next !== connection)
                ? [{ name, connection: next, revision }]
                : []
            }),
          )
        }}
      >
        {!readOnly && <Notice>{R.databaseShared}</Notice>}
        {databases.map((d, i) => {
          const extra = used.get(d.name)?.join(msg.common.listSep) ?? R.databaseAll
          return readOnly ? (
            <Form.Item key={d.name} label={d.name} extra={extra}>
              <Hint>{d.registered ? d.connection : R.databaseMissing}</Hint>
            </Form.Item>
          ) : (
            <Form.Item key={d.name} label={d.name} name={'db' + i} extra={extra}>
              <DatabaseSelect env={env} aria-label={d.name} />
            </Form.Item>
          )
        })}
      </Form>
    </FormDrawer>
  )
}
