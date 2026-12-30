import { useState } from 'react'
import type { ActionRequest } from '@/api/schema'
import { msg } from '@/i18n'
import { Checkbox, Disclosure, Form, FormModal, Notice, NumberInput, useConfirm } from '@/kit'
import type { productionConfirmMeta } from '@/lib/env'
import { formatDuration } from '@/lib/format'
import type { DeliveryProject } from '../api'
import { executionPlan, retryConfirmMessage } from '../util'

const DT = msg.delivery.detail

export type ExecutionChoice = {
  action: 'start' | 'retry'
  revision?: string
  confirmEnvironment?: string
}

type StartSettings = Pick<
  ActionRequest,
  'overallTimeoutSeconds' | 'batchSize' | 'maxConcurrency' | 'failureTolerancePercent'
>

export function ProjectExecutionDialog({
  project,
  choice,
  prod,
  submitting,
  error,
  onExecute,
  onClose,
}: {
  project: DeliveryProject
  choice: ExecutionChoice
  prod: ReturnType<typeof productionConfirmMeta>
  submitting: boolean
  error?: string
  onExecute: (
    request: ActionRequest & { action: ExecutionChoice['action'] },
  ) => void | Promise<unknown>
  onClose: () => void
}) {
  const confirm = useConfirm()
  const [startSettings, setStartSettings] = useState<StartSettings>({})
  const startInput = (field: keyof StartSettings) => ({
    precision: 0,
    value: startSettings[field],
    onChange: (value: number | null) =>
      setStartSettings((prev) => ({ ...prev, [field]: value ?? undefined })),
  })
  const [retryUseLatest, setRetryUseLatest] = useState(false)
  const starting = choice.action === 'start'
  // 没有要执行的计划项时，批次、并发这些都用不上
  const remaining = starting ? executionPlan(project).remaining : undefined
  const idle = remaining === 0
  const title = starting ? DT.startTitle(project.name) : DT.retryTitle
  const submitText = DT.actions[choice.action]
  const body = starting ? DT.startBody(remaining) : retryConfirmMessage(project)
  // Batch changes invalidate a suggestion. Only send a timeout the operator chose.
  const suggested =
    startSettings.batchSize === undefined ? project.suggestedTimeoutSeconds : undefined

  function submit() {
    if (submitting) return
    const payload = {
      action: choice.action,
      expectedExecutionRevision: choice.revision,
      confirmEnvironment: choice.confirmEnvironment,
      ...(starting ? startSettings : { useLatestParams: retryUseLatest }),
    }
    if (!prod.isProd) {
      onExecute(payload)
      return
    }
    const options = starting
      ? DT.startOptions(
          startSettings.overallTimeoutSeconds,
          startSettings.batchSize,
          startSettings.maxConcurrency,
          startSettings.failureTolerancePercent,
        )
      : ''
    void confirm({
      title,
      content: body + options,
      okText: submitText,
      ...prod.confirmProps,
      onOk: () => onExecute(payload),
    })
  }
  return (
    <FormModal
      open
      title={title}
      submitText={submitText}
      submitting={submitting}
      error={error}
      onClose={onClose}
      onSubmit={submit}
    >
      <div className="flex flex-col gap-3">
        <p>{body}</p>
        {starting ? (
          <>
            {(project.reinstallItems ?? []).length > 0 && (
              <Notice type="warning">
                {DT.reinstallNotice(
                  (project.reinstallItems ?? []).length,
                  project.reinstallItems ?? [],
                )}
              </Notice>
            )}
            <Form>
              {!idle && (
                <Disclosure label={DT.strategy}>
                  <Form.Item label={DT.batchSizeLabel}>
                    <NumberInput
                      min={1}
                      max={1000}
                      placeholder={DT.byService}
                      {...startInput('batchSize')}
                    />
                  </Form.Item>
                  <Form.Item label={DT.maxConcurrencyLabel}>
                    <NumberInput
                      min={1}
                      max={1000}
                      placeholder={DT.byService}
                      {...startInput('maxConcurrency')}
                    />
                  </Form.Item>
                  <Form.Item label={DT.failureToleranceLabel}>
                    <NumberInput
                      min={0}
                      max={100}
                      placeholder={DT.byService}
                      {...startInput('failureTolerancePercent')}
                    />
                  </Form.Item>
                  <Form.Item
                    label={DT.overallTimeoutLabel}
                    extra={
                      suggested
                        ? DT.overallTimeoutHelp(suggested, formatDuration(suggested))
                        : DT.batchTimeoutHelp
                    }
                  >
                    <NumberInput
                      min={60}
                      max={86400}
                      step={300}
                      placeholder={suggested ? String(suggested) : DT.autoTimeout}
                      {...startInput('overallTimeoutSeconds')}
                    />
                  </Form.Item>
                </Disclosure>
              )}
            </Form>
          </>
        ) : (
          <>
            <Checkbox checked={retryUseLatest} onChange={(next) => setRetryUseLatest(next)}>
              {DT.retryUseLatestParams}
            </Checkbox>
            <span className="text-13 text-muted-foreground">{DT.retryUseLatestParamsHelp}</span>
          </>
        )}
      </div>
    </FormModal>
  )
}
