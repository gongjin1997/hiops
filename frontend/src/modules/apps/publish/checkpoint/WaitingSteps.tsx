import { useEffect, useRef } from 'react'
import { msg } from '@/i18n'
import { Button, Mono, Notice } from '@/kit'
import type { FlowRunDetail } from '../api'
import L from './messages.json'
import { waiting } from './rules'

const D = msg.release.workflows.detailPage

/** 这一步通过以后接着执行哪几步 */
const nextSteps = (data: FlowRunDetail, key: string) =>
  (data.run.spec?.steps ?? []).filter((s) => s.after?.includes(key)).map((s) => s.key)

function Row({
  data,
  step,
  located,
  locked,
  onChoose,
}: {
  data: FlowRunDetail
  step: string
  located: boolean
  locked: boolean
  onChoose: (action: 'approve' | 'reject', key: string) => void
}) {
  const row = useRef<HTMLDivElement>(null)
  // 从总览“去处理”进来：焦点直接到这一条
  useEffect(() => {
    if (located) row.current?.focus()
  }, [located])
  const next = nextSteps(data, step)
  return (
    <div
      ref={row}
      role="group"
      tabIndex={-1}
      aria-label={D.waitingFor(step)}
      aria-current={located || undefined}
      className="flex flex-wrap items-center gap-x-3 gap-y-2 rounded-md outline-none focus-visible:ring-2 focus-visible:ring-ring"
    >
      <span className="min-w-0 flex-1 basis-40">
        <Mono>{step}</Mono> {next.length ? D.waitingNext(next.join(msg.common.listSep)) : ''}
      </span>
      <span className="flex shrink-0 gap-2">
        <Button
          variant="destructive-outline"
          size="sm"
          disabled={locked}
          onClick={() => onChoose('reject', step)}
        >
          {L.reject}
        </Button>
        <Button size="sm" disabled={locked} onClick={() => onChoose('approve', step)}>
          {L.approve}
        </Button>
      </span>
    </div>
  )
}

/** 等人确认的步骤放在最前面，按钮就在旁边：人来这一页多半就是为了它。 */
export function WaitingSteps({
  data,
  requested,
  locked,
  onChoose,
}: {
  data: FlowRunDetail
  requested?: string
  locked: boolean
  onChoose: (action: 'approve' | 'reject', key: string) => void
}) {
  const keys = data.steps.filter((s) => waiting(data, s.key)).map((s) => s.key)
  if (!keys.length) return null
  return (
    <Notice type="warning" title={D.waitingTitle(keys.length)}>
      <div className="mt-2 flex flex-col gap-2">
        {keys.map((key) => (
          <Row
            key={key}
            data={data}
            step={key}
            located={key === requested}
            locked={locked}
            onChoose={onChoose}
          />
        ))}
      </div>
    </Notice>
  )
}
