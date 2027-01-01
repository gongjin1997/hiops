import { useEffect, useRef } from 'react'
import { useQueryClient } from '@tanstack/react-query'

import { msg } from '@/i18n'
import { useMe, useNavigation } from '@/lib/auth'
import { useEnvironments } from '@/lib/env'
import type { FieldError } from '@/lib/request/errors'
import { context, current, type Session } from '../workflowSession'
import type { FlowTemplateRow, ScheduleRecord } from '../api'
import { useWorkflowRevision } from '../revisions'
import { ProjectSelect } from '../flowProjects/ProjectSelect'
import { DeployFields, EffectiveBindings } from './Fields'
import { fields, schedulable, type Bindings } from './model'
import L from './messages.json'
import { Button, FormGroup, FormSection, Notice, useErrorFocus } from '@/kit'

export function useBindingScope(env: string) {
  const nav = useNavigation(env)
  const actor = useMe()
  const envs = useEnvironments()
  if (!nav.error && !actor.error && !envs.error)
    return context(env, nav.data, actor.data, envs.data)
}

export function StepBindings({
  session,
  template,
  value,
  update,
  busy,
  errors,
  manual,
}: {
  session: Session
  template: FlowTemplateRow
  value: Bindings
  update: (b: Bindings) => void
  busy: boolean
  errors?: FieldError[]
  manual?: boolean
}) {
  const root = useRef<HTMLDivElement>(null)
  const focusErrors = useErrorFocus(root)
  useEffect(() => {
    if (busy || !errors?.length) return
    // 定时任务表单的普通字段由 useAction 定位，绑定区只处理自己的错误。
    if (
      manual ||
      errors.every(({ field }) => field === 'bindings' || field.startsWith('bindings.'))
    ) {
      focusErrors()
    }
  }, [manual, busy, errors, focusErrors])
  if (!manual && !schedulable(template)) return <Notice type="warning">{L.unsupported}</Notice>
  const rows = template.spec.steps.filter(
    (st) => st.kind === 'wait_acceptance' || (st.kind === 'deploy' && (!manual || session.deploy)),
  )
  if (!rows.length) return null
  if (!manual && !session.deploy) return <Notice type="warning">{L.denied}</Notice>
  const topErrors: string[] = []
  const groups = new Map(
    rows.map((st) => [st.key, { messages: [] as string[], values: {} as Record<string, string> }]),
  )
  for (const { field, message } of errors ?? []) {
    const [scope, key, sub, extra] = field.split('.')
    if (scope !== 'bindings' && !manual) continue
    const group = scope === 'bindings' && key ? groups.get(key) : undefined
    if (!group) topErrors.push(message)
    else if (
      !sub ||
      extra !== undefined ||
      (sub !== 'deliveryProjectId' && !fields.some((f) => f === sub))
    )
      group.messages.push(message)
    else group.values[sub] = [group.values[sub], message].filter(Boolean).join(msg.common.listSep)
  }
  return (
    <>
      <FormSection
        topic="params"
        hint={rows.some((s) => s.kind === 'deploy') ? L.overrideTip : undefined}
      >
        {L.bound}
      </FormSection>
      <div ref={root} className="flex flex-col gap-6">
        {topErrors.length > 0 && <Notice type="error">{topErrors.join(msg.common.listSep)}</Notice>}
        {rows.map((st) => {
          const group = groups.get(st.key)!
          const binding = Object.hasOwn(value, st.key) ? value[st.key] : {}
          const set = (patch: Bindings[string]) => {
            const next = { ...value }
            if (Object.keys(patch).length) next[st.key] = patch
            else delete next[st.key]
            update(next)
          }
          if (st.kind === 'wait_acceptance')
            return (
              <FormGroup key={st.key} title={st.key}>
                <ProjectSelect
                  session={session}
                  busy={busy}
                  id={binding.deliveryProjectId}
                  error={[...group.messages, group.values.deliveryProjectId]
                    .filter(Boolean)
                    .join(msg.common.listSep)}
                  change={(deliveryProjectId) => set({ deliveryProjectId })}
                />
              </FormGroup>
            )
          return (
            <FormGroup key={st.key} title={st.key}>
              <DeployFields
                session={session}
                value={st.release!}
                busy={busy}
                change={() => undefined}
                fieldErrors={group.values}
                groupError={group.messages.join(msg.common.listSep)}
                override={{ binding, set }}
              />
            </FormGroup>
          )
        })}
      </div>
    </>
  )
}

export function SchedulePreview({
  row,
  detail,
  session,
}: {
  row: ScheduleRecord
  detail?: ScheduleRecord
  session: Session
}) {
  const client = useQueryClient()
  const revision = useWorkflowRevision(session, row.templateId, row.revision)
  if (!current(client, session) || revision.isFetching) return <Notice>{msg.common.loading}</Notice>
  if (revision.error || !revision.data)
    return (
      <Notice
        type="warning"
        action={
          <Button variant="outline" size="sm" onClick={() => void revision.refetch()}>
            {msg.common.retry}
          </Button>
        }
      >
        {L.unreadable}
      </Notice>
    )
  return <EffectiveBindings session={session} row={row} detail={detail} template={revision.data} />
}
