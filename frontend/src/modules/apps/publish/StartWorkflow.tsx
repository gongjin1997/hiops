import { useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import type { WorkflowRevisionOption, WorkflowTemplateSummary } from '@/api/schema'
import { msg } from '@/i18n'
import { Field, FormDrawer, RemoteSelect, useConfirm } from '@/kit'
import { productionConfirmMeta, useCurrentEnvironment } from '@/lib/env'
import { useAction } from '@/lib/query/action'
import { workflowRunHref } from '@/lib/executions/links'
import { isApiError } from '@/lib/request/errors'
import { useNavigate } from '@/lib/router'
import { useIntent } from '../intent'
import { releaseKeys, startWorkflowRun } from './api'
import type { Bindings } from './deploySteps/model'
import { StepBindings } from './deploySteps/StepBindings'
import { Review, useReview } from './software/Review'
import { problem } from '../foundation/api'
import { current, type Session } from './workflowSession'
import { useRevisionOptions, useWorkflowRevision } from './revisions'
import { RevisionNotice, WorkflowSteps } from './WorkflowSteps'

const W = msg.release.workflows

function RevisionPick({
  session,
  row,
  value,
  disabled,
  onChange,
}: {
  session: Session
  row: WorkflowTemplateSummary
  value: number
  disabled?: boolean
  onChange: (revision: number) => void
}) {
  const options = useRevisionOptions(session, { template: row.id })
  const key = row.id + ':' + value
  return (
    <Field label={W.selectRevision}>
      <RemoteSelect<WorkflowRevisionOption>
        {...options}
        aria-label={W.selectRevision}
        placeholder={W.searchRevision}
        disabled={disabled}
        value={key}
        labels={{
          [key]:
            value === row.revision ? W.revisionOption(value, row.stepCount, true) : 'v' + value,
        }}
        itemLabel={(item) =>
          W.revisionOption(item.revision, item.stepCount, item.revision === row.revision)
        }
        onChange={(_, item) => {
          if (!item || item.template !== row.id || value === item.revision) return
          onChange(item.revision)
        }}
      />
    </Field>
  )
}

export function StartWorkflow({
  session,
  row,
  close,
}: {
  session: Session
  row: WorkflowTemplateSummary
  close: () => void
}) {
  const { env } = session
  const { env: environment } = useCurrentEnvironment()
  const prod = productionConfirmMeta(environment, env)
  const client = useQueryClient()
  const confirm = useConfirm()
  const navigate = useNavigate()
  const intent = useIntent()
  const [revision, choose] = useState(row.revision)
  const [bindings, bind] = useState<Bindings>({})
  const query = useWorkflowRevision(session, row.id, revision)
  const selected = query.error || query.isFetching ? undefined : query.data
  const title = W.startTitle(selected?.name ?? row.name, revision)
  const missingProject = selected?.spec.steps.some(
    (step) =>
      step.kind === 'wait_acceptance' &&
      (!session.read ||
        !Object.hasOwn(bindings, step.key) ||
        !bindings[step.key].deliveryProjectId),
  )
  const preview = useReview(session, selected)
  const ready =
    !!selected && session.execute && !missingProject && (!preview.required || !!preview.review)
  const start = useAction(
    async () => {
      if (
        !ready ||
        selected.id !== row.id ||
        selected.revision !== revision ||
        !current(client, session)
      )
        throw new Error(W.revisionFailed)
      const body = {
        template: row.id,
        revision,
        ...(preview.review ? { previewDigest: preview.review.digest } : {}),
        confirmEnvironment: prod.isProd ? prod.confirmEnvironment : undefined,
        ...(Object.keys(bindings).length ? { bindings } : {}),
      }
      return startWorkflowRun(env, body, intent.key(env, body))
    },
    {
      invalidate: [releaseKeys.workflows(env)],
      errorToast: false,
      success: W.started,
      onSuccess: (res) => {
        intent.reset()
        if (!current(client, session)) return
        navigate(workflowRunHref(env, res.id))
      },
    },
  )
  const errors = isApiError(start.error) ? start.error.fieldErrors : undefined
  const editable = selected?.spec.steps.some(
    (step) => step.kind === 'wait_acceptance' || (session.deploy && step.kind === 'deploy'),
  )
  const submit = () => {
    if (!ready || start.isPending || !current(client, session)) return
    if (prod.isProd) {
      void confirm({
        title,
        content: W.prodStartBody,
        okText: W.startConfirm,
        ...prod.confirmProps,
        onOk: () => start.mutateAsync(),
      })
      return
    }
    start.mutate()
  }
  return (
    <FormDrawer
      open
      dirty={Object.keys(bindings).length > 0}
      size={720}
      title={title}
      submitText={W.startConfirm}
      submitting={start.isPending}
      submitDisabled={!ready}
      error={
        start.error &&
        !(editable && errors?.length && errors.every((f) => f.field.startsWith('bindings.')))
          ? problem(start.error)
          : undefined
      }
      onClose={() => {
        if (!start.isPending) close()
      }}
      onSubmit={submit}
    >
      <div className="flex flex-col gap-4">
        {row.revision > 1 && (
          <RevisionPick
            session={session}
            row={row}
            value={revision}
            disabled={start.isPending}
            onChange={(id) => {
              bind({})
              start.reset()
              choose(id)
            }}
          />
        )}
        {!selected ? (
          <RevisionNotice query={query} />
        ) : (
          <>
            <WorkflowSteps steps={selected.spec.steps} />
            {preview.required && (
              <Review state={preview} busy={start.isPending} refresh={() => start.reset()} />
            )}
            {editable && (
              <StepBindings
                key={revision}
                manual
                session={session}
                template={selected}
                busy={start.isPending}
                errors={errors}
                value={bindings}
                update={(next) => {
                  bind(next)
                  start.reset()
                }}
              />
            )}
          </>
        )}
      </div>
    </FormDrawer>
  )
}
