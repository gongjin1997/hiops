import { usePermissions } from '@/lib/auth'
import { envHref } from '@/lib/env'
import { enc } from '@/lib/request/client'
import {
  deploymentRecordHref,
  validRunId,
  workflowRunHref,
  jobRecordHref,
} from '@/lib/executions/links'
import { formatDuration, secondsBetween } from '@/lib/format'
import { incidentName } from '@/lib/overview/incidentName'
import { msg } from '@/i18n'
import { Hint, NameLink, Time } from '@/kit'
import { useCheckRuns, type Incident } from './api'
import T from './incidentMessages.json'

export const episodeSeconds = (item: Incident) =>
  secondsBetween(item.firstSeen, item.sourceResolvedAt)

export const episodeDuration = (item: Incident) => formatDuration(episodeSeconds(item))

export function incidentHref(env: string, item: Incident, has: (key: string) => boolean) {
  const id = item.sourceId
  if (!id) return
  if (item.kind === 'api' && has('observe.metric:read')) {
    return envHref(env, 'monitor/metrics') + '?route=' + enc(id)
  }
  if (item.kind === 'service_check' && has('observe.metric:read')) {
    return envHref(env, 'monitor/checks') + '?check=' + enc(id)
  }
  if (item.kind === 'node' && has('node.agent:read')) {
    return envHref(env, 'assets/nodes/agents/' + enc(id))
  }
  if (!validRunId(id)) return
  if (item.kind === 'job' && has('ops.record:read')) {
    return jobRecordHref(env, id)
  }
  if (item.kind === 'workflow' && has('flow.workflow:read')) {
    return workflowRunHref(env, id)
  }
  const release = item.kind === 'release' ? id : item.kind === 'uncertain' ? item.releaseId : null
  if (release && validRunId(release) && has('deploy.record:read')) {
    return deploymentRecordHref(env, 'release', release)
  }
}

export function IncidentSource({ env, item }: { env: string; item: Incident }) {
  const perms = usePermissions(env)
  const to = !perms.error && incidentHref(env, item, perms.has)
  const label = incidentName(item) || item.sourceId
  return to ? <NameLink to={to}>{label}</NameLink> : <span>{label || msg.common.empty}</span>
}

export function LatestCheck({ env, id }: { env: string; id: string }) {
  const runs = useCheckRuns(env, id)
  const latest = runs.data?.items?.[0]
  if (runs.isLoading) return <Hint>{T.reading}</Hint>
  if (runs.error || !latest || latest.checkId !== id || latest.envId !== env) {
    return <Hint>{msg.common.empty}</Hint>
  }
  return (
    <div className="flex flex-col gap-1">
      <span>{latest.summary}</span>
      <Hint>
        <Time value={latest.startedAt} />
      </Hint>
    </div>
  )
}
