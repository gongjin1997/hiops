// 编排模板的步骤一览（页面设计「编排流程」）：抽屉顶部按顺序列出每一步的标识、类型和前置，只读。
import type { ReactNode } from 'react'
import { msg } from '@/i18n'
import { hueOf } from '@/lib/kind'
import { labelOf } from '@/lib/status'
import type { FlowNode } from './api'
import type { useWorkflowRevision } from './revisions'
import { Button, Hint, Mono, Tag, Notice } from '@/kit'

const W = msg.release.workflows

export function WorkflowSteps({ steps, extra }: { steps: FlowNode[]; extra?: ReactNode }) {
  return (
    <div className="flex max-h-44 shrink-0 flex-wrap items-start gap-2 overflow-y-auto border-b px-6 py-4">
      <ol aria-label={W.stepsLabel} className="flex min-w-0 flex-1 flex-wrap gap-2">
        {steps.map((step, index) => (
          <li
            key={step.key}
            className="flex min-w-0 max-w-full items-center gap-2 rounded-md border bg-area px-2.5 py-1.5 text-13"
          >
            <span aria-hidden className="tabular-nums text-muted-foreground">
              {index + 1}
            </span>
            <Mono>{step.key}</Mono>
            <Tag hue={hueOf('flowStep', step.kind)}>
              {labelOf(W.stepKinds, step.kind, 'release.stepKind')}
            </Tag>
            {step.foundation && <Hint>{step.foundation.instance}</Hint>}
            {!!step.after?.length && (
              <Hint>{W.stepAfterText(step.after.join(msg.common.listSep))}</Hint>
            )}
          </li>
        ))}
      </ol>
      {extra}
    </div>
  )
}

export function RevisionNotice({ query }: { query: ReturnType<typeof useWorkflowRevision> }) {
  return query.isFetching ? (
    <Hint>{msg.common.loading}</Hint>
  ) : (
    <Notice type="error">
      {W.revisionFailed}{' '}
      <Button variant="link" onClick={() => void query.refetch()}>
        {msg.common.retry}
      </Button>
    </Notice>
  )
}
