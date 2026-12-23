import { msg } from '@/i18n'
import { envHref } from '@/lib/env'
import { enc } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import type { ChangePlan } from '../api'
import type { Access } from '../catalog/access'
import { valid } from '../catalog/data'
import { useBatch } from './read'
import { BatchVerifyError, type Batch, type BatchIssue, type Result } from './model'
import M from './messages.json'
import {
  type Column,
  CopyText,
  DataTable,
  ErrorState,
  ForbiddenState,
  Hint,
  LOADED,
  Loading,
  NameLink,
  Notice,
  rowExpansion,
  SectionTitle,
  Status,
  Time,
  TIME_WIDTH,
} from '@/kit'

const D = msg.release.releases.detailPage.nodeCols
const CD = msg.release.changes.detailPage

function issueMessage(issue?: BatchIssue) {
  if (issue === 'duplicate') return M.issueDuplicate
  if (issue === 'unplanned') return M.issueUnplanned
  if (issue === 'scope') return M.issueScope
  if (issue === 'unknown') return M.issueUnknown
  return M.unavailable
}

// 每台节点一行：节点、结果、说明、更新时间；它的事件在展开行里看（DESIGN.md 5.6 展开行），不再一台一个带边框的框。
function resultColumns(): Column<Result>[] {
  return [
    // 32 位节点编号不整串显示：有节点名写节点名（悬停看编号），没有时短显编号并可复制。
    {
      key: 'node',
      title: D.node,
      ellipsis: true,
      render: (_, { id, task }) =>
        task?.nodeName ? <span title={id}>{task.nodeName}</span> : <CopyText value={id} head={8} />,
    },
    // 状态列放得下 5 字“结果待确认”与状态点（双核实测约 124px），避免 1280/1920 截断且右栏不横溢。
    {
      key: 'state',
      title: D.status,
      width: 140,
      render: (_, { task }) =>
        !task ? (
          <Hint>{M.missingNode}</Hint>
        ) : (
          <Status domain="release" value={task.resultUncertain ? 'uncertain' : task.status} />
        ),
    },
    {
      key: 'message',
      title: D.message,
      ellipsis: true,
      render: (_, { task }) => task?.message || msg.common.empty,
    },
    {
      key: 'at',
      title: D.updatedAt,
      width: TIME_WIDTH,
      render: (_, { task }) => (task ? <Time value={task.updatedAt} /> : msg.common.empty),
    },
  ]
}

function Events({ task, events }: Result) {
  return (
    <div className="flex flex-col gap-1">
      {task && (
        <Hint>
          {M.task} · <CopyText value={task.id} head={8} />
        </Hint>
      )}
      {events.length === 0 ? (
        <Hint>
          {M.events} · {msg.common.empty}
        </Hint>
      ) : (
        events.map((ev) => (
          <span key={ev.seq}>
            <Hint>
              <Time value={ev.createdAt} /> · {M.event} #{ev.seq}
            </Hint>{' '}
            · {ev.message || msg.common.empty}
          </span>
        ))
      )}
    </div>
  )
}

export function BatchPanel({
  access,
  plan,
  batch,
}: {
  access: Access
  plan: ChangePlan
  batch: Batch
}) {
  const query = useBatch(access, plan, batch)
  const { link, ids } = batch
  if (batch.ambiguous) return <Notice type="warning">{issueMessage(batch.issue)}</Notice>
  if (!link)
    return (
      <div className="flex flex-col gap-3">
        <Notice>{M.none}</Notice>
        <SectionTitle>{M.planned}</SectionTitle>
        {ids.length ? (
          <div className="flex flex-wrap gap-2">
            {ids.map((id) => (
              <CopyText key={id} value={id} head={8} />
            ))}
          </div>
        ) : (
          <Hint>{M.noNodes}</Hint>
        )}
      </div>
    )
  if (query.error) {
    if (query.error instanceof BatchVerifyError)
      return <Notice type="warning">{query.error.message}</Notice>
    if (isApiError(query.error) && query.error.status === 404)
      return <Notice type="warning">{M.releaseMissing}</Notice>
    if (isApiError(query.error) && [401, 403].includes(query.error.status))
      return <ForbiddenState />
    return <ErrorState error={query.error} onRetry={() => void query.refetch()} />
  }
  if (!query.data) return <Loading />
  const verifiedId =
    query.data.env === access.env &&
    query.data.releaseId === link.releaseId &&
    valid(query.data.releaseId)
      ? query.data.releaseId
      : undefined
  if (!verifiedId) return <Notice type="warning">{M.issueScope}</Notice>
  return (
    <div className="flex flex-col gap-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap items-center gap-2">
          <span>{M.release} ·</span>
          <CopyText value={verifiedId} head={8} />
          <NameLink to={envHref(access.env, `release/releases/${enc(verifiedId)}`)}>
            {CD.openRelease}
          </NameLink>
        </div>
        {query.data.status && <Status domain="release" value={query.data.status} />}
      </div>
      <SectionTitle>
        {M.planned} · {ids.length}
      </SectionTitle>
      <DataTable<Result>
        variant="inset"
        noFoot
        columns={resultColumns()}
        data={query.data.rows}
        rowKey={(r) => r.id}
        query={LOADED}
        expansion={rowExpansion<Result>({
          show: M.showEvents,
          hide: M.hideEvents,
          name: (r) => r.task?.nodeName || r.id,
          render: (row) => <Events {...row} />,
        })}
        empty={{ title: M.missingNode }}
      />
    </div>
  )
}
