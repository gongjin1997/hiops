// 发布详情（docs/design/页面设计.md 7.12，P7）：展示目标节点进度与不确定回执提示、实时事件日志，支持终止、重试与回滚。
import { useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { useNavigate, useParams } from '@/lib/router'

import { msg } from '@/i18n'
import { usePageCrumbs } from '@/lib/page/meta'
import { LogViewer } from '@/domain/Log/LogViewer'
import { usePermissions } from '@/lib/auth'
import { envHref, productionConfirmMeta, useCurrentEnvironment, useRequiredEnvId } from '@/lib/env'
import { useAction } from '@/lib/query/action'
import { enc } from '@/lib/request/client'
import { isTerminal, labelOf } from '@/lib/status'
import { releaseAction, releaseKeys } from '../api'
import { releaseEventsToLogLines } from '../util'
import { useAccess, type Access } from '../catalog/access'
import { useDetail } from '../records/read'
import { latestSeq, merge, useEarlierEvents, useProgress } from '../records/events'
import L from '../catalog/messages.json'
import { NodeProgress, TaskFacts } from '../nodeSelection/Progress'
import { eventsFor, nodeName } from '../nodeSelection/tasks'
import {
  Button,
  Checkbox,
  CheckboxGroup,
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
  useConfirm,
} from '@/kit'

const R = msg.release.releases
const D = R.detailPage
const ST = msg.status.release

/** 重试、回滚前勾选要处理的节点（R-11），默认全选；支持全选切换并在多节点时框内滚动。 */
function NodePick({
  options,
  onChange,
}: {
  options: { value: string; label: string }[]
  onChange: (ids: string[]) => void
}) {
  const [value, setValue] = useState(() => options.map((o) => o.value))
  const allChecked = value.length === options.length
  const someChecked = value.length > 0 && value.length < options.length
  const update = (next: string[]) => {
    setValue(next)
    onChange(next)
  }
  return (
    <div className="flex flex-col gap-2">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <span className="font-medium">{R.pickNodes}</span>
        <Checkbox
          checked={allChecked}
          indeterminate={someChecked}
          onChange={(next) => update(next ? options.map((o) => o.value) : [])}
        >
          {R.pickNodesAll(value.length, options.length)}
        </Checkbox>
      </div>
      <div className="max-h-[15rem] overflow-auto">
        <CheckboxGroup
          options={options}
          value={value}
          onChange={(ids) => update(ids.map(String))}
        />
      </div>
      {value.length === 0 && <span className="text-destructive">{R.pickNodesRequired}</span>}
    </div>
  )
}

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
  const { env: envObj } = useCurrentEnvironment()
  const prod = productionConfirmMeta(envObj, env)
  const navigate = useNavigate()
  const perms = usePermissions(env)
  const confirm = useConfirm()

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

  const alive = useRef(true)
  useLayoutEffect(() => {
    alive.current = true
    return () => {
      alive.current = false
    }
  }, [])
  const act = useAction(
    (
      payload:
        | 'cancel'
        | 'retry'
        | 'rollback'
        | {
            action: 'cancel' | 'retry' | 'rollback'
            confirmEnvironment?: string
            nodeIds?: string[]
          },
    ) =>
      !alive.current || !access.current()
        ? Promise.reject(new Error(L.denied))
        : typeof payload === 'string'
          ? releaseAction(env, id ?? '', payload)
          : releaseAction(env, id ?? '', payload.action, {
              ...(payload.confirmEnvironment
                ? { confirmEnvironment: payload.confirmEnvironment }
                : {}),
              ...(payload.nodeIds ? { nodeIds: payload.nodeIds } : {}),
            }),
    {
      invalidate: [releaseKeys.release(env, id ?? ''), releaseKeys.releases(env)],
      onSuccess: (res, vars) => {
        const action = typeof vars === 'string' ? vars : vars.action
        if (alive.current && access.current() && action !== 'cancel' && res?.id && res.id !== id)
          navigate(envHref(env, `release/releases/${enc(res.id)}`))
      },
    },
  )

  const nodes = useMemo(
    () =>
      [...(rel?.nodes ?? [])].sort(
        (a, b) => a.nodeName.localeCompare(b.nodeName) || a.nodeId.localeCompare(b.nodeId),
      ),
    [rel?.nodes],
  )
  const nodeNameMap = useMemo(() => new Map(nodes.map((n) => [n.nodeId, nodeName(n)])), [nodes])
  const picked = useRef<string[]>([])
  // 重试只针对失败或已取消的节点，回滚只针对安装成功的节点；多于一个时让用户勾选。
  const pickable = (action: 'retry' | 'rollback') =>
    nodes
      .filter((n) =>
        action === 'retry'
          ? n.status === 'failed' || n.status === 'cancelled'
          : n.status === 'succeeded',
      )
      .map((n) => ({ value: n.nodeId, label: nodeName(n) }))
  const pickContent = (action: 'retry' | 'rollback', body: string) => {
    const options = pickable(action)
    picked.current = options.map((o) => o.value)
    return options.length > 1 ? (
      <div className="flex flex-col gap-3">
        <div>{body}</div>
        <NodePick
          options={options}
          onChange={(ids) => {
            picked.current = ids
          }}
        />
      </div>
    ) : (
      body
    )
  }
  const pickedNodes = (action: 'retry' | 'rollback') => {
    const all = pickable(action).length
    if (picked.current.length === 0) throw new Error(R.pickNodesRequired)
    return all > 1 && picked.current.length < all ? [...picked.current] : undefined
  }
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
                loading={act.isPending}
                onClick={() =>
                  void confirm({
                    title: R.cancelTitle(rel.name),
                    content: R.cancelBody,
                    okText: R.cancel,
                    danger: true,
                    onOk: () => act.mutateAsync('cancel'),
                  })
                }
              >
                {R.cancel}
              </Button>
            )}
            {canExec && (rel.status === 'failed' || rel.status === 'cancelled') && (
              <Button
                loading={act.isPending}
                onClick={() => {
                  if (prod.isProd || pickable('retry').length > 1) {
                    void confirm({
                      title: prod.isProd ? R.prodRetryTitle(rel.name) : R.retryPickTitle(rel.name),
                      content: pickContent(
                        'retry',
                        prod.isProd ? R.prodRetryBody : R.retryPickBody,
                      ),
                      okText: R.retry,
                      ...prod.confirmProps,
                      onOk: () =>
                        act.mutateAsync({
                          action: 'retry',
                          confirmEnvironment: prod.confirmEnvironment,
                          nodeIds: pickedNodes('retry'),
                        }),
                    })
                    return
                  }
                  act.mutate('retry')
                }}
              >
                {R.retry}
              </Button>
            )}
            {canRollback && !running && pickable('rollback').length > 0 && (
              <Button
                variant="destructive-outline"
                loading={act.isPending}
                onClick={() =>
                  void confirm({
                    title: prod.isProd ? R.prodRollbackTitle(rel.name) : R.rollbackTitle(rel.name),
                    content: pickContent(
                      'rollback',
                      prod.isProd ? R.prodRollbackBody : R.rollbackBody,
                    ),
                    okText: R.rollback,
                    danger: true,
                    ...prod.confirmProps,
                    onOk: () =>
                      act.mutateAsync({
                        action: 'rollback',
                        confirmEnvironment: prod.confirmEnvironment,
                        nodeIds: pickedNodes('rollback'),
                      }),
                  })
                }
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
          {/* 日志区一直在：没有事件时工具条照样能换节点范围、加载早期事件，正文写明原因（DESIGN.md 5.16）。 */}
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
