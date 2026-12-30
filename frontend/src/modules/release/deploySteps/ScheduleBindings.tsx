import { useEffect, useRef } from 'react'
import { useQueryClient } from '@tanstack/react-query'

import { msg } from '@/i18n'
import { useMe, useNavigation } from '@/lib/auth'
import { useEnvironments } from '@/lib/env'
import type { FieldError } from '@/lib/request/errors'
import { context, current, type Session } from '../flowProjects/lookup'
import type { FlowTemplateRow, ScheduleRecord } from '../api'
import { useWorkflowRevision } from '../revisions'
import { DeployFields, EffectiveBindings } from './Fields'
import { fields, schedulable, type Bindings } from './model'
import L from './messages.json'
import { Button, FormGroup, FormSection, Hint, Notice, useErrorFocus } from '@/kit'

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
  const root = useRef<HTMLDivElement>(null)
  const focusErrors = useErrorFocus(root)
  useEffect(() => {
    if (busy || !errors?.length) return
    // 定时任务表单的普通字段由 useAction 定位，绑定区只处理自己的错误。
    if (
      anyTemplate ||
      errors.every(({ field }) => field === 'bindings' || field.startsWith('bindings.'))
    ) {
      focusErrors()
    }
  }, [anyTemplate, busy, errors, focusErrors])
  if (!anyTemplate && !schedulable(template)) return <Notice type="warning">{L.unsupported}</Notice>
  const rows = template.spec.steps.filter((st) => st.kind === 'deploy')
  if (!rows.length) return null
  if (!session.deploy) return <Notice type="warning">{L.denied}</Notice>
  const topErrors: string[] = []
  const groups = new Map(
    rows.map((st) => [st.key, { messages: [] as string[], values: {} as Record<string, string> }]),
  )
  for (const { field, message } of errors ?? []) {
    const [scope, key, sub, extra] = field.split('.')
    if (scope !== 'bindings' && !anyTemplate) continue
    const group = scope === 'bindings' && key ? groups.get(key) : undefined
    if (!group) topErrors.push(message)
    else if (!sub || extra !== undefined || !fields.some((f) => f === sub))
      group.messages.push(message)
    else group.values[sub] = [group.values[sub], message].filter(Boolean).join(msg.common.listSep)
  }
  // 放在表单最后：标题和说明，然后每个应用发布步骤一组（FormGroup，组与组之间一条分隔线，不画框）
  return (
    <>
      <FormSection topic="params">{L.bound}</FormSection>
      <div ref={root} className="flex flex-col gap-6">
        <Hint>{L.overrideTip}</Hint>
        {topErrors.length > 0 && <Notice type="error">{topErrors.join(msg.common.listSep)}</Notice>}
        {rows.map((st) => {
          const group = groups.get(st.key)!
          return (
            <FormGroup key={st.key} title={st.key}>
              <DeployFields
                session={session}
                value={st.release!}
                busy={busy}
                change={() => undefined}
                fieldErrors={group.values}
                groupError={group.messages.join(msg.common.listSep)}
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
  return <EffectiveBindings row={row} detail={detail} template={revision.data} />
}
