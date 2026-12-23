import { usePermissions } from '@/lib/auth'
import { envHref } from '@/lib/env'
import { enc } from '@/lib/request/client'
import { validRunId } from '@/lib/executions/links'
import { formatDuration, secondsBetween } from '@/lib/format'
import { msg } from '@/i18n'
import { Hint, NameLink, Time } from '@/kit'
import { useCheckRuns, type Incident } from './api'
import { formatMetricRoute } from './routeName'
import T from './incidentMessages.json'

/** 告警只写对象的名称：发生了什么由“来源”列说明，服务端给服务检查加的前缀去掉。 */
export function incidentName(item: Incident) {
  if (item.kind === 'api') return formatMetricRoute(item.sourceId)
  return item.kind === 'service_check' && item.name.startsWith(T.checkPrefix)
    ? item.name.slice(T.checkPrefix.length)
    : item.name
}

export function episodeDuration(item: Incident) {
  return formatDuration(secondsBetween(item.firstSeen, item.sourceResolvedAt))
}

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
    return envHref(env, 'assets/nodes') + '?q=' + enc(item.name)
  }
  if (!validRunId(id)) return
  if (item.kind === 'job' && has('ops.record:read')) {
    return envHref(env, 'ops/runs/' + enc(id)) + '?source=ops_job'
  }
  if (item.kind === 'workflow' && has('flow.workflow:read')) {
    return envHref(env, 'release/workflows/runs/' + enc(id))
  }
  const release = item.kind === 'release' ? id : item.kind === 'uncertain' ? item.releaseId : null
  if (release && validRunId(release) && has('release.release:read')) {
    return envHref(env, 'release/releases/' + enc(release))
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
  if (
    runs.error ||
    !latest ||
    latest.checkId !== id ||
    (latest.projectId && latest.projectId !== env)
  ) {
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
