import { utf8Bytes } from '@/lib/utf8'
import { useState } from 'react'

import { msg } from '@/i18n'
import type { FlowRunDetail } from '../api'
import { currentChoice, reasonError, type Choice } from './rules'
import L from './messages.json'
import { CopyText, Digits, Field, FormModal, Hint, Mono, Textarea } from '@/kit'

type Props = {
  data: FlowRunDetail
  choice: Choice
  busy: boolean
  refreshing: boolean
  error: string
  onClose: () => void
  submit: (value: string) => void
}

export function DecisionDialog({ data, choice, busy, refreshing, error, onClose, submit }: Props) {
  const [value, setValue] = useState('')
  const [tried, setTried] = useState(false)
  const stale = !currentChoice(data, choice)
  const invalid = reasonError(value)
  const label = L[choice.action]
  return (
    <FormModal
      open
      title={label + L.name}
      readOnly={stale}
      submitText={label}
      submitting={busy || refreshing}
      danger={choice.action === 'reject'}
      onClose={onClose}
      error={stale ? L.old : error}
      onSubmit={() => {
        setTried(true)
        if (!stale && !invalid && !busy && !refreshing) submit(value)
      }}
    >
      <div className="flex flex-col gap-3">
        <div className="flex flex-wrap items-center gap-2">
          <Hint>{L.run}</Hint>
          <strong>{data.run.spec.name}</strong>
          <Digits>v{data.run.revision}</Digits>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <Hint>{msg.release.workflows.runCols.id}</Hint>
          <CopyText value={data.run.id} />
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <Hint>{L.step}</Hint>
          <Mono>{choice.key}</Mono>
        </div>
        <Hint>
          {choice.action === 'approve' ? L.confirm : L.refuse}
          {L.record}
        </Hint>
        <Field label={msg.common.reason} error={tried ? invalid : undefined}>
          <Textarea
            aria-label={msg.common.reason}
            autoFocus
            rows={4}
            value={value}
            aria-invalid={!!(tried && invalid)}
            placeholder={msg.common.reasonOptionalPlaceholder}
            disabled={busy || stale}
            onChange={(event) => setValue(event.target.value)}
          />
          <div className="flex flex-wrap items-center justify-between gap-2">
            <Hint>{L.reasonHint}</Hint>
            <Hint>
              {utf8Bytes(value)} / 2400 {L.bytes}
            </Hint>
          </div>
        </Field>
      </div>
    </FormModal>
  )
}
