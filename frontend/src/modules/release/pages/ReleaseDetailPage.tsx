// 发布详情（页面设计「发布记录」，执行详情模式）：展示目标节点进度与不确定回执提示、实时事件日志，支持终止、重试与回滚。
import { useEffect, useMemo, useState } from 'react'
import { useParams } from '@/lib/router'

import { msg } from '@/i18n'
import { usePageCrumbs } from '@/lib/page/meta'
import { LogViewer } from '@/domain/Log/LogViewer'
import { usePermissions } from '@/lib/auth'
import { useRequiredEnvId } from '@/lib/env'
import { isTerminal, labelOf } from '@/lib/status'
import { useReleaseActions } from '../records/Actions'
import { releaseEventsToLogLines } from '../util'
import { useAccess, type Access } from '../catalog/access'
import { useDetail } from '../records/read'
import { latestSeq, merge, useEarlierEvents, useProgress } from '../records/events'
import L from '../catalog/messages.json'
import { NodeProgress, TaskFacts } from '../nodeSelection/Progress'
import { eventsFor, nodeName } from '../nodeSelection/tasks'
import {
  Button,
  ConfirmProvider,
  CopyText,
  ErrorState,
  ForbiddenState,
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
  Tag,
  Time,
} from '@/kit'

const R = msg.release.releases
const D = R.detailPage
const ST = msg.status.release

export function ReleaseDetailPage() {
  const env = useRequiredEnvId()
  const { id } = useParams<{ id: string }>()
  const identity = useAccess(env)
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
  const [streaming, setStreaming] = useState(false)
  const query = useDetail(access, id, streaming)
  const rel = query.data
  const live = query.isSuccess && !!rel && !isTerminal('release', rel.status)
  const snapshotEvents = useMemo(() => rel?.events ?? [], [rel?.events])
  const snapshotAfter = useMemo(() => latestSeq(snapshotEvents), [snapshotEvents])
  const stream = useProgress(access, id, live, snapshotAfter)
  useEffect(() => setStreaming(live && stream.status === L.live), [live, stream.status])
  const refetchDetail = query.refetch
  const streamed = stream.items.length
  useEffect(() => {
    if (!streamed) return
    const t = window.setTimeout(() => void refetchDetail(), 300)
    return () => window.clearTimeout(t)
  }, [streamed, refetchDetail])
  const earlier = useEarlierEvents(access, id, snapshotEvents)
  const clearEarlier = earlier.clear
  useEffect(() => {
    if (stream.status === L.denied) clearEarlier()
  }, [stream.status, clearEarlier])
  const [node, setNode] = useState('')
  usePageCrumbs([rel && { label: rel.name }])

  const nodes = useMemo(
    () =>
      [...(rel?.nodes ?? [])].sort(
        (a, b) => a.nodeName.localeCompare(b.nodeName) || a.nodeId.localeCompare(b.nodeId),
      ),
    [rel?.nodes],
  )
  const nodeNameMap = useMemo(() => new Map(nodes.map((n) => [n.nodeId, nodeName(n)])), [nodes])
  const active = nodes.find((row) => row.id === node)
  const logLines = useMemo(() => {
    const events = merge(earlier.items, snapshotEvents, stream.items)
    return releaseEventsToLogLines(
      active ? eventsFor(events, active) : node ? [] : events,
      nodeNameMap,
    )
  }, [earlier.items, snapshotEvents, stream.items, node, active, nodeNameMap])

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

  if (earlier.error === 'denied' || stream.status === L.denied || stream.status === L.streamError) {
    const title = earlier.error === 'denied' ? L.denied : stream.status
    return (
      <ErrorState
        title={title}
        error={new Error(title)}
        onRetry={() => {
          void query.refetch().then((result) => {
            if (result.isSuccess) {
              earlier.clear()
              stream.retry(latestSeq(result.data?.events ?? []))
            }
          })
        }}
      />
    )
  }

  const running = rel.status === 'queued' || rel.status === 'running'
  const okCount = nodes.filter((n) => n.status === 'succeeded').length
  const runCount = nodes.filter((n) => n.status === 'running').length
  const failCount = nodes.filter((n) => n.status === 'failed').length
  const waitCount = nodes.filter((n) => n.status === 'queued').length
  const cancelled = nodes.filter((n) => n.status === 'cancelled').length

  return (
    <SplitPanel
      side={
        <>
          <ObjectSummary
            name={rel.name}
            meta={<StatusBadge domain="release" value={rel.status} />}
            facts={[
              { label: D.facts.app, value: <Mono>{rel.application}</Mono> },
              { label: D.facts.targetEnv, value: <Tag>{rel.environment}</Tag> },
              {
                label: D.facts.artifact,
                value: <Mono>{`${rel.artifactName}@${rel.artifactVersion}`}</Mono>,
              },
              { label: L.configId, value: <CopyText value={rel.configVersionId} head={8} /> },
              { label: D.facts.op, value: labelOf(R.op, rel.operation, 'release.operation') },
              { label: D.facts.createdAt, value: <Time value={rel.createdAt} /> },
            ]}
          />
          <PaneSection>
            <NodeProgress
              nodes={nodes}
              group={[rel.application, rel.environment].join(' · ')}
              active={active}
              choose={setNode}
            />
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
            {canExec && running && (
              <Button
                variant="destructive-outline"
                loading={act.busy}
                onClick={() => act.cancel(rel)}
              >
                {R.cancel}
              </Button>
            )}
            {canExec && (rel.status === 'failed' || rel.status === 'cancelled') && (
              <Button loading={act.busy} onClick={() => act.derive(rel.id, 'retry')}>
                {R.retry}
              </Button>
            )}
            {canRollback && !running && nodes.some((n) => n.status === 'succeeded') && (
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
            <SegmentBar
              total={nodes.length}
              parts={[
                { tone: 'success', label: ST.succeeded, count: okCount },
                { tone: 'processing', label: ST.running, count: runCount },
                { tone: 'error', label: ST.failed, count: failCount },
                { tone: 'neutral', label: ST.queued, count: waitCount },
                { tone: 'neutral', label: ST.cancelled, count: cancelled },
              ]}
            />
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
            running={running}
            empty={earlier.canLoad ? L.earlierHint : D.noEvents}
            filename={`release-${rel.id}.log`}
            ariaLabel={D.logsTitle}
            title={
              <div className="flex flex-wrap items-center gap-2">
                <span className="font-medium">{D.logsTitle}</span>
                <Select
                  size="sm"
                  className="w-40"
                  aria-label={L.eventSource}
                  value={node}
                  onChange={setNode}
                  options={[
                    { label: L.allNodes, value: '' },
                    ...nodes.map((n) => ({ value: n.id, label: nodeName(n) })),
                  ]}
                />
                {running && <Hint>{stream.status}</Hint>}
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
