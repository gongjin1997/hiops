import { useMemo, useState } from 'react'

import { stepLabel } from '../stepInputs'
import { stepKeyAt } from '../util'
import { msg } from '@/i18n'
import type { StepTypeDescriptor, TemplateParam, TemplateStep } from '../api'
import s from '../apps.module.css'
import L from './messages.json'
import { previewCommon, type PreviewRow } from './plan'
import { Button, FormDrawer, Hint, Notice, SectionTitle, Tag } from '@/kit'

type Props = {
  steps: TemplateStep[]
  index: number
  registry?: StepTypeDescriptor[]
  params: TemplateParam[]
  apply?: (next: TemplateStep[]) => void
}

function Child({ row, index, preview }: { row: PreviewRow; index: number; preview: boolean }) {
  const { step, name, type, issues, warning } = row
  const S = msg.apps.editor.steps
  return (
    <div className="border-t pt-3">
      <div className="flex items-start gap-3">
        <span className="inline-flex h-[1.5rem] w-[1.5rem] flex-none items-center justify-center rounded bg-accent text-13 font-semibold">
          {index + 1}
        </span>
        <div className="flex min-w-0 flex-col gap-1 [overflow-wrap:anywhere]">
          <div className="flex flex-wrap items-center gap-1">
            <strong>{name || L.unknown}</strong>
            {type && <Tag>{type}</Tag>}
            {step?.disable && <Tag>{L.disabled}</Tag>}
          </div>
          {step && preview && (
            <Hint>
              {S.key} · {step.key} · {L.incoming} · {step.dependsOn?.join(', ') || L.sequential}
            </Hint>
          )}
          {!!row.fields?.length && !issues.length && step?.type !== 'sleepStep' && (
            <Hint>
              {L.inputs} · {row.fields.map(stepLabel).join(msg.common.listSep)}
            </Hint>
          )}
          {step?.type === 'sleepStep' && !issues.length && (
            <Hint>
              {String(step.config?.seconds ?? 0)} {L.seconds} {String(step.config?.millis ?? 0)}{' '}
              {L.millis}
            </Hint>
          )}
          {step?.policy && (
            <div className="flex flex-wrap items-center gap-2">
              {step.policy.timeoutSeconds && (
                <Hint>
                  {S.timeout} · {step.policy.timeoutSeconds}
                </Hint>
              )}
              {step.policy.retryCount !== undefined && (
                <Hint>
                  {S.retryCount} · {step.policy.retryCount}
                </Hint>
              )}
              {step.policy.onFailure && (
                <Hint>
                  {step.policy.onFailure === 'continue' ? S.onFailureContinue : S.onFailureFail}
                </Hint>
              )}
            </div>
          )}
          {step?.sourceComponent && (
            <Hint>
              {msg.apps.components.origin(step.sourceComponent.name, step.sourceComponent.revision)}
            </Hint>
          )}
          {!preview && row.originalKey && (
            <Hint>
              {S.key} · {row.originalKey}
            </Hint>
          )}
          {!preview && !!row.originalDeps?.length && (
            <Hint>
              {L.incoming} · {row.originalDeps.join(msg.common.listSep)}
            </Hint>
          )}
          {issues.map((issue) => (
            <div key={issue} className="text-13 text-destructive">
              {L.child} {index + 1} · {issue}
            </div>
          ))}
          {warning && <div className={s.stepWarn}>{warning}</div>}
        </div>
      </div>
    </div>
  )
}

export function CommonPanel({ steps, index, registry, params, apply }: Props) {
  const step = steps[index]
  const plan = useMemo(
    () => previewCommon(steps, index, registry, params),
    [steps, index, registry, params],
  )
  const [opened, setOpened] = useState<typeof plan>()
  const rows = (preview: boolean) => (
    <>
      {plan.problems.map((reason) => (
        <Notice key={reason} type="warning">
          {reason}
        </Notice>
      ))}
      {plan.rows.map((row, i) => (
        <Child key={i} row={row} index={i} preview={preview} />
      ))}
    </>
  )

  return (
    <div className={s.stepPanel}>
      <SectionTitle
        extra={
          apply && (
            <Button variant="outline" onClick={() => setOpened(plan)}>
              {L.preview}
            </Button>
          )
        }
      >
        {step.name || L.title}
      </SectionTitle>
      <Notice type="warning" title={L.retired}>
        {L.privacy}
      </Notice>
      <Hint>
        {msg.apps.editor.steps.key} · {stepKeyAt(step, index)} · {L.incoming} ·{' '}
        {step.dependsOn?.join(', ') || L.sequential}
      </Hint>
      <SectionTitle>{L.original}</SectionTitle>
      {rows(false)}
      {apply && opened === plan && (
        <FormDrawer
          open
          title={L.previewTitle}
          readOnly={!plan.next}
          dirty={false}
          onClose={() => setOpened(undefined)}
          submitText={L.accept}
          onSubmit={() => {
            if (plan.next && opened === plan) apply(plan.next)
          }}
        >
          <div className="flex flex-col gap-3">
            {plan.next ? (
              <Notice>
                {L.noWrites}
                {L.copyHelp}
              </Notice>
            ) : (
              <Notice type="error">{L.blocked}</Notice>
            )}
            {rows(true)}
            {!!plan.affected.length && (
              <Notice>
                {plan.affected.join(', ')} · {L.downstream} {plan.last}
              </Notice>
            )}
          </div>
        </FormDrawer>
      )}
    </div>
  )
}
