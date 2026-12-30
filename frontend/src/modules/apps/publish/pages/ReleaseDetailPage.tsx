import { ConfigRevisionLink } from '@/domain/RepositoryFiles/ConfigRevisionLink'
// 发布详情（页面设计「发布记录」，执行详情模式）：展示目标节点进度与不确定回执提示、实时事件日志，支持终止、重试与回滚。
import { useEffect, useMemo, useState } from 'react'
import { useParams } from '@/lib/router'

import { msg } from '@/i18n'
import { usePageCrumbs } from '@/lib/page/meta'
import { LogViewer } from '@/domain/Log/LogViewer'
import { usePermissions } from '@/lib/auth'
import { useRequiredEnvId } from '@/lib/env'
import { releaseActive, retryableRelease } from '@/lib/executions/state'
import { labelOf, statusOf } from '@/lib/status'
import { useReleaseActions } from '../records/Actions'
import { releaseEventsToLogLines } from '../util'
import { useAccess, type Access } from '../catalog/access'
import { useDetail, useProgressRefresh } from '../records/read'
import { eventBounds, merge, useEarlierEvents, useProgress } from '../records/events'
import L from '../catalog/messages.json'
import { NodeProgress, TaskFacts } from '../nodeSelection/Progress'
import { eventsFor, nodeName, taskProgress } from '../nodeSelection/tasks'
import {
  Button,
  ConfirmProvider,
  ErrorState,
  FailureNotice,
  ForbiddenState,
  PageLoading,
  Hint,
  Loading,
  LogPane,
  Mono,
  Notice,
  ObjectSummary,
  Panel,
  PaneSection,
  SegmentBar,
  Select,
  SplitPanel,
  StatusBadge,
  Time,
} from '@/kit'

const R = msg.release.releases
const D = R.detailPage

export function ReleaseDetailPage() {
  const env = useRequiredEnvId()
  const { id } = useParams<{ id: string }>()
  const { loading, scope: identity } = useAccess(env)
  if (loading) return <PageLoading />
  if (!identity || !id) return <ForbiddenState />
  return (
    <ConfirmProvider key={identity.key + id}>
      <Detail access={identity} id={id} />
    </ConfirmProvider>
  )
}

function Detail({ access, id }: { access: Access; id: string }) {
  const env = access.env
  const perms = usePermissions(env)
  const act = useReleaseActions(access)

  const canExec = perms.has('release.release:execute')
  const canRollback = perms.has('release.release:rollback') || canExec

  // R-19：事件流连上后停掉 3 秒轮询，改为收到进度事件时刷新详情；断线时恢复轮询
  const [pausePolling, setPausePolling] = useState(false)
  const query = useDetail(access, id, pausePolling)
  const rel = query.data
  const live = query.isSuccess && releaseActive(rel?.status)
  const snapshotEvents = useMemo(() => rel?.events ?? [], [rel?.events])
  const bounds = useMemo(() => eventBounds(snapshotEvents), [snapshotEvents])
  const earlier = useEarlierEvents(access, id, bounds)
  const denied = earlier.error === 'denied'
  const stream = useProgress(access, id, live && !denied, bounds.last)
  const blocked = denied || stream.status === L.denied || stream.status === L.streamError
  useEffect(
    () => setPausePolling(blocked || (live && stream.status === L.live)),
    [blocked, live, stream.status],
  )
  useProgressRefresh(
    query,
    live && !blocked ? stream.items[stream.items.length - 1]?.seq : undefined,
  )
  const clearEarlier = earlier.clear
  useEffect(() => {
    if (stream.status === L.denied) clearEarlier()
  }, [stream.status, clearEarlier])
  // undefined 表示尚未选择，空串是操作人明确选中的“全部节点”。
  const [selectedNode, setNode] = useState<string>()
  usePageCrumbs([rel && { label: rel.name }])

  const nodes = useMemo(
    () =>
      [...(rel?.nodes ?? [])].sort(
        (a, b) => a.nodeName.localeCompare(b.nodeName) || a.nodeId.localeCompare(b.nodeId),
      ),
    [rel?.nodes],
  )
  const nodeNameMap = useMemo(() => new Map(nodes.map((n) => [n.nodeId, nodeName(n)])), [nodes])
  const progress = useMemo(() => taskProgress(nodes), [nodes])
  const node =
    selectedNode ??
    (rel?.status === 'failed' || rel?.status === 'unconfirmed' ? (progress.initialNode ?? '') : '')
  const active = nodes.find((row) => row.id === node)
  const events = useMemo(
    () => merge(earlier.items, snapshotEvents, stream.items),
    [earlier.items, snapshotEvents, stream.items],
  )
  const logLines = useMemo(
    () =>
      releaseEventsToLogLines(active ? eventsFor(events, active) : node ? [] : events, nodeNameMap),
    [events, node, active, nodeNameMap],
  )

  if (query.isLoading) {
    return (
      <SplitPanel
        side={
          <PaneSection>
            <Loading />
          </PaneSection>
        }
      >
        <PaneSection>
          <Loading rows={8} />
        </PaneSection>
      </SplitPanel>
    )
  }
  if (query.error || !rel) {
    return <ErrorState error={query.error} onRetry={() => void query.refetch()} />
  }

  if (blocked) {
    return (
      <ErrorState
        error={new Error(denied ? L.denied : stream.status)}
        onRetry={() => {
          void query.refetch().then((result) => {
            if (result.isSuccess) {
              earlier.clear()
              stream.retry(eventBounds(result.data?.events ?? []).last)
            }
          })
        }}
      />
    )
  }

  const parts = [...progress.totals].map(([state, count]) => ({
    ...statusOf('release', state),
    count,
  }))

  return (
    <SplitPanel
      phoneSideLabel={D.phoneNodes + msg.common.titleSep + statusOf('release', rel.status).label}
      side={
        <>
          <ObjectSummary
            name={rel.name}
            meta={<StatusBadge domain="release" value={rel.status} />}
            facts={[
              { label: D.facts.app, value: <Mono>{rel.application}</Mono> },
              {
                label: D.facts.artifact,
                value: <Mono>{`${rel.artifactName}@${rel.artifactVersion}`}</Mono>,
              },
              {
                label: L.configId,
                value: (
                  <ConfigRevisionLink env={env} id={rel.configVersionId} canRead={access.config} />
                ),
              },
              { label: D.facts.op, value: labelOf(R.op, rel.operation, 'release.operation') },
              { label: D.facts.createdAt, value: <Time value={rel.createdAt} /> },
            ]}
          />
          <PaneSection>
            <NodeProgress nodes={nodes} group={rel.application} active={active} choose={setNode} />
          </PaneSection>
        </>
      }
    >
      {/* 右栏（执行详情 P7）：卡片头是整次发布的进度和操作，日志撑满下面的高度，日志标题和节点范围放在日志工具条里，不再套一个带边框的日志框。 */}
      <Panel
        variant="plain"
        padding="none"
        title={D.progressTitle}
        extra={
          <div className="flex flex-wrap items-center gap-2">
            {canExec && live && (
              <Button
                variant="destructive-outline"
                loading={act.busy}
                onClick={() => act.cancel(rel)}
              >
                {R.cancel}
              </Button>
            )}
            {canExec && retryableRelease(rel.status) && (
              <Button loading={act.busy} onClick={() => act.derive(rel.id, 'retry')}>
                {R.retry}
              </Button>
            )}
            {canRollback &&
              (rel.status === 'succeeded' || retryableRelease(rel.status)) &&
              nodes.some((n) => n.status === 'succeeded') && (
                <Button
                  variant="destructive-outline"
                  loading={act.busy}
                  onClick={() => act.derive(rel.id, 'rollback')}
                >
                  {R.rollback}
                </Button>
              )}
          </div>
        }
      >
        <LogPane>
          <PaneSection>
            {rel.status === 'unconfirmed' && <Notice>{R.confirming}</Notice>}
            <FailureNotice
              total={progress.totals.get('failed')}
              items={progress.failures.map((task) => ({
                id: task.id,
                name: nodeName(task),
                reason: task.message,
              }))}
              onSelect={setNode}
            />
            <SegmentBar total={nodes.length} parts={parts} />
            {active && <TaskFacts task={active} />}
            {earlier.error === 'error' && (
              <Notice
                type="error"
                action={
                  <Button variant="link" onClick={() => void earlier.load()}>
                    {L.retry}
                  </Button>
                }
              >
                {L.earlierError}
              </Notice>
            )}
          </PaneSection>
          {/* 日志区一直在：没有事件时工具条照样能换节点范围、加载早期事件，正文写明原因（DESIGN.md「代码与日志」）。 */}
          <LogViewer
            key={node}
            lines={logLines}
            running={live}
            empty={earlier.canLoad ? L.earlierHint : D.noEvents}
            filename={`release-${rel.id}.log`}
            ariaLabel={D.logsTitle}
            title={
              <div className="flex min-w-0 flex-wrap items-center gap-2">
                <span className="whitespace-nowrap font-medium">{D.logsTitle}</span>
                <Select
                  size="sm"
                  className="w-32"
                  aria-label={L.eventSource}
                  value={node}
                  onChange={setNode}
                  options={[
                    { label: L.allNodes, value: '' },
                    ...nodes.map((n) => ({ value: n.id, label: nodeName(n) })),
                  ]}
                />
                {live && <Hint>{stream.status}</Hint>}
                {earlier.canLoad && (
                  <Button
                    variant="outline"
                    size="sm"
                    loading={earlier.loading}
                    onClick={() => void earlier.load()}
                  >
                    {earlier.loaded > 0 ? L.loadMoreEarlier : L.loadEarlier}
                  </Button>
                )}
                {earlier.complete && <Hint>{L.earlierLoaded}</Hint>}
              </div>
            }
          />
        </LogPane>
      </Panel>
    </SplitPanel>
  )
}
