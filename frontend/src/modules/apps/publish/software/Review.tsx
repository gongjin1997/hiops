import { useQuery, useQueryClient } from '@tanstack/react-query'
import type { FoundationTarget, WorkflowPreview, WorkflowRevision } from '@/api/schema'
import { MaintenanceNotice } from '@/domain/HostPicker/Maintenance'
import { msg } from '@/i18n'
import { Button, DescriptionList, FormGroup, Hint, Notice } from '@/kit'
import { envApi } from '@/lib/env'
import { api } from '@/lib/request/client'
import { problem } from '../../foundation/api'
import { MediaFiles } from '../../foundation/Media'
import T from '../../foundation/messages.json'
import { current, type Session } from '../workflowSession'
import L from './messages.json'

function validTarget(t?: FoundationTarget) {
  return (
    !!t &&
    !!t.host &&
    !!t.nodeId &&
    !!t.user &&
    !!t.planId &&
    !!t.revision &&
    typeof t.maintenance === 'boolean' &&
    typeof t.localOnly === 'boolean' &&
    ['install', 'existing', 'recheck'].includes(t.action) &&
    (t.action === 'recheck') === !!t.previousStackId &&
    !!t.parameters &&
    typeof t.parameters === 'object' &&
    !Array.isArray(t.parameters) &&
    Object.values(t.parameters).every((v) => typeof v === 'string') &&
    (!t.media ||
      (t.action === 'install' &&
        !!t.media.id &&
        Array.isArray(t.media.files) &&
        t.media.files.length > 0 &&
        t.media.files.every((f) => f?.name && /^[a-f0-9]{64}$/.test(f.sha256))))
  )
}

export function useReview(session: Session, row?: WorkflowRevision) {
  const client = useQueryClient()
  const steps = row?.spec.steps.filter((s) => s.kind === 'foundation') ?? []
  const required = steps.length > 0
  const query = useQuery({
    queryKey: [session.env, 'apps', 'workflowPreview', session.key, row?.id, row?.revision],
    enabled: required && session.execute && session.runSoftware,
    queryFn: async ({ signal }) => {
      if (!row || !current(client, session)) throw new Error(L.needsRun)
      const data = await api.post<WorkflowPreview>(
        envApi(session.env, '/workflows/preview'),
        row.spec,
        { signal, expectedStatus: 200 },
      )
      if (!current(client, session)) throw new Error(L.needsRun)
      if (
        !/^[a-f0-9]{64}$/.test(data?.digest) ||
        !data.targets ||
        Object.keys(data.targets).length !== steps.length ||
        steps.some((s) => {
          const t = data.targets[s.key]
          const d = s.foundation
          return (
            !d ||
            !Object.hasOwn(data.targets, s.key) ||
            !validTarget(t) ||
            (d.host && t.host !== d.host) ||
            (t.action !== 'recheck' && d.action !== t.action)
          )
        })
      )
        throw new Error(L.invalid)
      return data
    },
    retry: false,
    gcTime: 0,
    staleTime: 0,
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
    refetchOnMount: 'always',
  })
  const allowed = session.runSoftware && session.execute
  const review = allowed && required && !query.isFetching && !query.error ? query.data : undefined
  return { steps, required, review, allowed, query }
}

export function Review({
  state,
  busy,
  refresh,
}: {
  state: ReturnType<typeof useReview>
  busy: boolean
  refresh: () => void
}) {
  const { steps, allowed, query, review } = state
  if (!allowed) return <Notice type="warning">{L.needsRun}</Notice>
  return (
    <>
      <div className="flex flex-wrap items-center justify-between gap-2">
        <span className="font-medium">{L.preview}</span>
        <Button
          variant="link"
          disabled={busy || query.isFetching}
          onClick={() => {
            refresh()
            void query.refetch()
          }}
        >
          {L.retry}
        </Button>
      </div>
      {query.isFetching ? (
        <Hint>{L.loading}</Hint>
      ) : !review ? (
        <Notice type="error">{problem(query.error) ?? L.invalid}</Notice>
      ) : (
        <>
          <Hint>{L.confirm}</Hint>
          {steps.map(({ key, foundation: d }) => {
            const t = review.targets[key]
            return (
              <FormGroup
                key={key}
                title={[key, d?.instance, d?.template, d?.version].join(msg.common.titleSep)}
              >
                <div className="flex flex-col gap-3">
                  {t.maintenance && <MaintenanceNotice names={[t.host]} />}
                  {t.action === 'recheck' && <Hint>{L.check}</Hint>}
                  <DescriptionList
                    columns={2}
                    items={[
                      { label: L.resolved, value: T[t.action] },
                      { label: T.host, value: t.host },
                      { label: T.account, value: t.user },
                      { label: T.scope, value: t.localOnly ? T.localOnly : T.shared },
                      ...Object.entries(t.parameters).map(([label, value]) => ({
                        label,
                        value: value || msg.common.empty,
                      })),
                      ...(t.stageRoot ? [{ label: L.stage, value: t.stageRoot }] : []),
                    ]}
                  />
                  {t.media && <MediaFiles files={t.media.files} />}
                </div>
              </FormGroup>
            )
          })}
        </>
      )}
    </>
  )
}
