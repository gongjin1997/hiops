import { useQuery, useQueryClient } from '@tanstack/react-query'

import type { WorkflowRevision, WorkflowRevisionOptions } from '@/api/schema'
import { msg } from '@/i18n'
import { envApi } from '@/lib/env'
import { api, enc } from '@/lib/request/client'
import { releaseKeys, type FlowTemplateRow } from './api'
import { current, type Session } from './workflowSession'
import { validKind } from './software/model'
import { graphOK } from './deploySteps/model'
import D from './deploySteps/messages.json'

const W = msg.release.workflows
const limit = 20

type RevisionFilter = { template?: string }

const validRevision = (n: number) => Number.isInteger(n) && n > 0 && n <= 2147483647

export async function readRevisionOptions(
  env: string,
  filter: RevisionFilter,
  q: string,
  cursor: string,
  signal: AbortSignal,
) {
  const page = await api.get<WorkflowRevisionOptions>(envApi(env, '/workflows/template-options'), {
    signal,
    expectedStatus: 200,
    query: {
      q: q.trim(),
      template: filter.template,
      limit,
      cursor,
    },
  })
  const items = page?.items
  const nextCursor = page?.nextCursor
  const seen = new Set<string>()
  if (
    !Array.isArray(items) ||
    items.length > limit ||
    (nextCursor !== undefined &&
      (typeof nextCursor !== 'string' ||
        !nextCursor.trim() ||
        nextCursor === cursor ||
        !items.length))
  )
    throw new Error(W.optionsFailed)
  for (const row of items) {
    if (
      typeof row?.template !== 'string' ||
      !row.template.trim() ||
      (filter.template && row.template !== filter.template) ||
      typeof row.name !== 'string' ||
      !row.name.trim() ||
      !validRevision(row.revision) ||
      row.id !== row.template + ':' + row.revision ||
      seen.has(row.id) ||
      !Number.isInteger(row.stepCount) ||
      row.stepCount < 1 ||
      row.stepCount > 100 ||
      typeof row.waitsForAcceptance !== 'boolean' ||
      (row.requiresPreview !== undefined && typeof row.requiresPreview !== 'boolean')
    )
      throw new Error(W.optionsFailed)
    seen.add(row.id)
  }
  return { items, nextCursor }
}

export function useRevisionOptions(session: Session, filter: RevisionFilter = {}) {
  const client = useQueryClient()
  return {
    queryKey: [...releaseKeys.workflows(session.env), session.key, 'options', filter],
    fetchPage: async (q: string, cursor: string, signal: AbortSignal) => {
      if (!current(client, session)) throw new Error(D.denied)
      const page = await readRevisionOptions(session.env, filter, q, cursor, signal)
      if (!current(client, session)) throw new Error(D.denied)
      return page
    },
    clearable: false,
    texts: { noMatch: W.noMatch, failed: W.optionsFailed },
  }
}

export async function readWorkflowRevision(
  env: string,
  template: string,
  revision: number,
  signal: AbortSignal,
): Promise<FlowTemplateRow> {
  if (!template || !validRevision(revision)) throw new Error(W.revisionFailed)
  const row = await api.get<WorkflowRevision>(
    envApi(env, `/workflows/templates/${enc(template)}/revisions/${revision}`),
    { signal, expectedStatus: 200 },
  )
  const steps = row?.spec?.steps
  if (
    row?.id !== template ||
    row.revision !== revision ||
    typeof row.name !== 'string' ||
    !row.name.trim() ||
    row.name !== row.spec?.name ||
    !Array.isArray(steps) ||
    !steps.length ||
    steps.length > 100 ||
    steps.some(
      (step) => !step?.key || !step.kind || (step.after != null && !Array.isArray(step.after)),
    )
  )
    throw new Error(W.revisionFailed)
  const normalized = steps.map((step) => ({ ...step, after: step.after ?? [] }))
  if (!graphOK(normalized) || normalized.some((s) => !validKind(s)))
    throw new Error(W.revisionFailed)
  return { ...row, spec: { name: row.name, steps: normalized } }
}

export function useWorkflowRevision(session: Session, template?: string, revision?: number) {
  const client = useQueryClient()
  return useQuery({
    enabled: !!template && !!revision,
    queryKey: [...releaseKeys.workflowRevisions(session.env), session.key, template, revision],
    queryFn: async ({ signal }) => {
      if (!template || !revision || !current(client, session)) throw new Error(D.denied)
      const row = await readWorkflowRevision(session.env, template, revision, signal)
      if (!current(client, session)) throw new Error(D.denied)
      return row
    },
    retry: false,
    gcTime: 0,
    staleTime: 0,
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
  })
}
