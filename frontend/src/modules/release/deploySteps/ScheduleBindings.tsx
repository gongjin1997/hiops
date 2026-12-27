import { useQueryClient } from '@tanstack/react-query'

import { msg } from '@/i18n'
import { useMe, useNavigation } from '@/lib/auth'
import { useEnvironments } from '@/lib/env'
import type { FieldError } from '@/lib/request/errors'
import { context, current, type Session } from '../flowProjects/lookup'
import { useWorkflows, type FlowTemplateRow, type ScheduleRecord } from '../api'
import { DeployFields, EffectiveBindings } from './Fields'
import { schedulable, type Bindings } from './model'
import L from './messages.json'
import { Button, FormGroup, FormSection, Hint, Notice } from '@/kit'

export function useBindingScope(env: string) {
  const nav = useNavigation(env)
  const actor = useMe()
  const envs = useEnvironments()
  if (!nav.error && !actor.error && !envs.error)
    return context(env, nav.data, actor.data, envs.data)
}

export function ScheduleBindings({
  session,
  template,
  value,
  update,
  busy,
  errors,
  anyTemplate,
}: {
  session: Session
  template: FlowTemplateRow
  value: Bindings
  update: (b: Bindings) => void
  busy: boolean
  errors?: FieldError[]
  /** 手动启动编排时（R-08）任何模板都可以覆盖部署步骤的参数，不限于能定时的模板 */
  anyTemplate?: boolean
}) {
  if (!anyTemplate && !schedulable(template)) return <Notice type="warning">{L.unsupported}</Notice>
  const rows = template.spec.steps.filter((st) => st.kind === 'deploy')
  if (!rows.length) return null
  if (!session.deploy) return <Notice type="warning">{L.denied}</Notice>
  const topErrors = (errors ?? []).filter((f) => f.field === 'bindings').map((f) => f.message)
  // 放在表单最后：标题和说明，然后每个应用发布步骤一组（FormGroup，组与组之间一条分隔线，不画框）
  return (
    <>
      <FormSection>{L.bound}</FormSection>
      <div className="flex flex-col gap-6">
        <Hint>{L.overrideTip}</Hint>
        {topErrors.length > 0 && <Notice type="error">{topErrors.join(msg.common.listSep)}</Notice>}
        {rows.map((st) => {
          const prefix = `bindings.${st.key}`
          const stepFields: Record<string, string> = {}
          const groupMsgs: string[] = []
          for (const f of errors ?? []) {
            if (f.field === prefix) {
              groupMsgs.push(f.message)
            } else if (f.field.startsWith(prefix + '.')) {
              const sub = f.field.slice(prefix.length + 1)
              stepFields[sub] = stepFields[sub]
                ? `${stepFields[sub]}${msg.common.listSep}${f.message}`
                : f.message
            }
          }
          return (
            <FormGroup key={st.key} title={st.key}>
              <DeployFields
                session={session}
                value={st.release!}
                busy={busy}
                change={() => undefined}
                bindingStep={st.key}
                fieldErrors={stepFields}
                groupError={groupMsgs.length ? groupMsgs.join(msg.common.listSep) : undefined}
                override={{
                  binding: Object.hasOwn(value, st.key) ? value[st.key] : {},
                  set(patch) {
                    const next = { ...value }
                    if (Object.keys(patch).length) next[st.key] = patch
                    else delete next[st.key]
                    update(next)
                  },
                }}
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
  const workflows = useWorkflows(session.env, session.key)
  if (!current(client, session) || workflows.isFetching)
    return <Notice>{msg.common.loading}</Notice>
  const matches = workflows.data?.templates.filter(
    (t) => t.id === row.templateId && t.revision === row.revision,
  )
  if (workflows.error || matches?.length !== 1)
    return (
      <Notice
        type="warning"
        action={
          <Button variant="outline" size="sm" onClick={() => void workflows.refetch()}>
            {msg.common.retry}
          </Button>
        }
      >
        {L.unreadable}
      </Notice>
    )
  return <EffectiveBindings row={row} detail={detail} template={matches[0]} />
}
