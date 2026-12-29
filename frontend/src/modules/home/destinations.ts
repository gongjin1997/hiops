import { authKeys, type Me, type Navigation } from '@/lib/auth'
import type { QueryClient } from '@tanstack/react-query'
import { envApi, envHref } from '@/lib/env'
import { api, enc } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import { readProjects } from '@/lib/overview/projects'
import { readTasks } from './api'
import { taskAccess, type AttentionRow } from './attention'
import type { AttentionItem } from '@/api/schema'
import type { Check, RecordView, Target } from './taskTypes'
import L from './taskMessages.json'

interface Latest {
  envId: string
  product: string
  versionId: string
  id: string
  gateSatisfied: boolean
  createdAt: string
  failedCount: number
  services?: string[]
}
interface Step {
  key: string
  kind: string
  state?: string
}
interface Detail {
  run: { id: string; state: string; spec: { steps: Step[] } }
  steps: Step[]
}

export function validCheckpoint(task: AttentionItem, detail: Detail) {
  if (
    task.type !== 'workflow_checkpoint' ||
    !task.stepKey ||
    !task.runId ||
    detail?.run?.id !== task.runId ||
    detail.run.state !== 'running' ||
    !Array.isArray(detail.run.spec?.steps) ||
    !Array.isArray(detail.steps)
  )
    return false
  const declared = detail.run.spec.steps.filter((row) => row?.key === task.stepKey)
  const actual = detail.steps.filter((row) => row?.key === task.stepKey)
  return (
    declared.length === 1 &&
    declared[0].kind === 'checkpoint' &&
    actual.length === 1 &&
    actual[0].kind === 'checkpoint' &&
    actual[0].state === 'waiting'
  )
}

export function sameCheck(env: string, check: Check, data: Latest) {
  return (
    !!data &&
    data.envId === env &&
    data.id === check.id &&
    data.versionId === check.versionId &&
    data.product === check.product &&
    data.gateSatisfied === check.expired
  )
}

export function matching(project: Target, env: string, check: Check) {
  return (
    project.scenario !== 'rollback' &&
    project.scenario !== 'dialingTest' &&
    project.envId === env &&
    project.id &&
    project.id !== '.' &&
    project.id !== '..' &&
    project.targetVersionId === check.versionId &&
    project.product === check.product
  )
}

export function sealed(project: Target) {
  return project.readOnly || project.status === 'accepted' || project.status === 'abandoned'
}

async function expiredTask(env: string, check: Check, active: () => boolean, signal: AbortSignal) {
  // latest 只能核对原号和通过状态，有效期仍以服务端按当前配置算出的待办为准。
  let cursor = ''
  const seen = new Set<string>()
  do {
    if (seen.has(cursor) || !active()) throw new Error(L.invalid)
    seen.add(cursor)
    const page = await readTasks(env, cursor, 200, signal)
    const entry = page.items.find(
      (t) =>
        t.type === 'precheck_expired' &&
        t.key === 'precheck_expired:' + check.id &&
        t.precheckId === check.id &&
        t.versionId === check.versionId &&
        t.product === check.product,
    )
    if (entry) return entry
    cursor = page.nextCursor
  } while (cursor)
}

export type Destination = { to: string } | { preview: RecordView }

export async function locate(
  client: QueryClient,
  env: string,
  actor: string,
  row: AttentionRow,
  signal: AbortSignal,
  choice?: string,
): Promise<Destination | undefined> {
  const origin = window.location.href
  const original = client.getQueryData<Me>(authKeys.me)?.user
  const active = () => {
    const me = client.getQueryState<Me>(authKeys.me)
    const nav = client.getQueryState<Navigation>(authKeys.navigation(env))
    return (
      !signal.aborted &&
      window.location.href === origin &&
      original?.id === actor &&
      me?.status === 'success' &&
      me.fetchStatus === 'idle' &&
      me.data?.user?.id === actor &&
      me.data.user.subjectType === original.subjectType &&
      nav?.status === 'success' &&
      nav.fetchStatus === 'idle' &&
      permitted(nav.data)
    )
  }
  const permitted = (nav?: Navigation) => {
    const has = (key: string) =>
      !!nav?.permissions?.includes(key) && !!nav.envPermissions?.includes(key)
    return (
      nav?.environmentId === env &&
      (row.task
        ? taskAccess(has)[row.task.type]
        : has('observe.metric:read') && has('delivery.project:read'))
    )
  }
  const options = {
    signal,
    expectedStatus: 200,
    get skipAuthRedirect() {
      return signal.aborted
    },
  }
  if (!active()) return
  const me = await api.get<Me>('/me', options)
  if (!active() || me?.user?.id !== actor || me.user.subjectType !== original?.subjectType) return
  const nav = await api.get<Navigation>('/me/navigation', {
    ...options,
    query: { environment: env },
  })
  if (!active()) return
  if (nav?.environmentId === env) client.setQueryData(authKeys.navigation(env), nav)
  if (!permitted(nav) || !active()) return
  if (row.task?.type === 'workflow_checkpoint' && row.task.runId && row.to) {
    const detail = await api.get<Detail>(
      envApi(env, `/workflows/runs/${enc(row.task.runId)}`),
      options,
    )
    if (active() && validCheckpoint(row.task, detail)) return { to: row.to }
    return
  }
  const check = row.check
  if (!check) return
  const task = check.expired ? await expiredTask(env, check, active, signal) : undefined
  if (!active() || (check.expired && !task)) return
  const projects = (await readProjects<Target>(env, signal, active)).filter((p) =>
    matching(p, env, check),
  )
  if (!active()) return
  const latestFor = (projectId?: string) =>
    api.get<Latest>(envApi(env, '/site/prechecks/latest'), {
      ...options,
      query: projectId ? { versionId: check.versionId, projectId } : { versionId: check.versionId },
    })
  const jumpTo = (project: Target): Destination => {
    client.removeQueries({ queryKey: [env, 'delivery', 'project', project.id], type: 'inactive' })
    client.removeQueries({
      queryKey: [env, 'delivery', 'precheck', project.id, check.versionId],
      type: 'inactive',
    })
    const path = 'delivery/projects/' + enc(project.id) + '/precheck'
    return {
      to: envHref(
        env,
        path + '?versionId=' + enc(check.versionId) + '&precheckId=' + enc(check.id),
      ),
    }
  }
  if (choice) {
    const chosen = projects.find((p) => p.id === choice)
    if (!chosen || sealed(chosen)) return
    const latest = await latestFor(chosen.id)
    if (!active() || !sameCheck(env, check, latest)) return
    return jumpTo(chosen)
  }
  const hintProjectId = check.expired ? task?.projectId : check.projectId
  const hinted = hintProjectId ? projects.find((p) => p.id === hintProjectId) : undefined
  if (hinted && !sealed(hinted)) {
    const latest = await latestFor(hinted.id)
    if (!active() || !sameCheck(env, check, latest)) return
    return jumpTo(hinted)
  }
  let latest: Latest | undefined
  let visibleProjects = projects
  try {
    const bare = await latestFor()
    if (!active()) return
    if (sameCheck(env, check, bare)) latest = bare
  } catch (e) {
    if (!isApiError(e) || e.status !== 404) throw e
  }
  const needScopedFilter =
    (!latest || (Array.isArray(latest.services) && latest.services.length > 0)) &&
    projects.length > 0
  if (needScopedFilter) {
    const matched: Target[] = []
    for (const project of projects) {
      if (!active()) return
      try {
        const candidate = await latestFor(project.id)
        if (!active()) return
        if (sameCheck(env, check, candidate)) {
          latest ??= candidate
          matched.push(project)
        }
      } catch (e) {
        if (!isApiError(e) || e.status !== 404) throw e
      }
    }
    visibleProjects = matched
  }
  if (!active() || !latest) return
  return {
    preview: {
      check,
      projects: visibleProjects,
      createdAt: latest.createdAt,
      failedCount: latest.failedCount,
    },
  }
}
