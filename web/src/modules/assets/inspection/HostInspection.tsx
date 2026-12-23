// 按主机巡检（docs/design/页面设计.md 7.15，D54）：巡检子页的主体。没有结果时是一张卡片：工具栏（登记概况、按主机巡检）和空态；
// 有结果时统计卡一行在上，结果卡片在下（Report）。开始巡检的范围和检查项在对话框里选（Setup）。
import { useEffect, useState, type ReactNode } from 'react'
import { Link } from '@/lib/router'
import { envHref } from '@/lib/env'
import M from '../salt/messages.json'

import { Download, Play } from 'lucide-react'
import { msg } from '@/i18n'
import { exportRows, Report } from './Report'
import { Setup } from './Setup'
import { useHostInspection } from './useHostInspection'
import type { Access } from './useScope'
import type { Row } from './results'
import L from './messages.json'
import I from '../sections/inspection.json'
import { Button, EmptyState, Hint, Notice, Panel } from '@/kit'

function Progress({ rows }: { rows: Row[] }) {
  const returned = rows.filter((r) => r.checkedAt).length
  const pending = rows.filter((r) => r.outcome === 'pending' || r.outcome === 'unchecked').length
  const failed = rows.filter((r) => r.outcome === 'failed').length
  const missing = rows.filter((r) => r.outcome === 'missing').length
  const unverified = rows.filter((r) => r.outcome === 'ok' && r.file === 'unchecked').length
  const complete = rows.filter(
    (r) =>
      r.checkedAt && r.outcome !== 'unchecked' && !(r.outcome === 'ok' && r.file === 'unchecked'),
  ).length
  return (
    <div className="flex flex-wrap items-center gap-2" role="status" aria-label={L.progressLabel}>
      <strong>
        {complete} / {rows.length} {L.complete}
      </strong>
      <Hint>
        {L.returned} {returned} {L.count}
      </Hint>
      {!!pending && (
        <Hint>
          {L.skipped} {pending} {L.count}
        </Hint>
      )}
      {!!unverified && (
        <Hint>
          {L.fileResults} {unverified} {L.count}
        </Hint>
      )}
      {!!failed && (
        <Hint>
          {L.responseFail} {failed} {L.count}
        </Hint>
      )}
      {!!missing && (
        <Hint>
          {L.noReply} {missing} {L.count}
        </Hint>
      )}
    </div>
  )
}

export function HostInspection({
  env,
  allowed,
  canStart = true,
  overview,
  canDispatch,
}: Access & { canDispatch?: boolean; canStart?: boolean; overview?: ReactNode }) {
  const [editing, edit] = useState(false)
  const { run, start, recheck, stop, error, reset, revoke } = useHostInspection({ env, allowed })
  useEffect(() => {
    if (!canStart) {
      edit(false)
      revoke()
    }
  }, [canStart, revoke])
  const begin = () => {
    if (!canStart) return
    reset()
    edit(true)
  }
  // 页面级操作：登记概况、导出（有结果时）和主按钮（巡检中换成“停止后续批次”）
  const file = run?.file
  const dispatch =
    canDispatch && file && 'ruleVersion' in file
      ? (row: Row) => {
          if (row.id !== file.assetId || row.file !== 'mismatch' || !row.binding || !row.master)
            return null
          const query = new URLSearchParams({ assetId: row.id, ruleVersion: file.ruleVersion })
          return (
            <Link to={envHref(env, 'assets/nodes/salt/files') + '?' + query}>{M.dispatch}</Link>
          )
        }
      : undefined
  const actions = (
    <>
      {overview}
      {canStart && run && !run.busy && (
        <Button
          variant="outline"
          onClick={() => {
            if (allowed()) exportRows(run.rows)
          }}
        >
          <Download aria-hidden />
          {L.export}
        </Button>
      )}
      {canStart &&
        (run?.busy ? (
          <Button variant="outline" onClick={stop}>
            {L.stop}
          </Button>
        ) : (
          <Button onClick={begin}>
            <Play aria-hidden />
            {run ? L.retake : L.start}
          </Button>
        ))}
    </>
  )
  const notices = (error ||
    run?.busy ||
    run?.stopped ||
    run?.error ||
    run?.file ||
    run?.rows.some((r) => r.blocked)) && (
    <div className="flex flex-col gap-2">
      {error && <Notice type="error">{error}</Notice>}
      {run?.busy && (
        <Notice>
          {run.file ? L.stage : L.stageHost} {L.abort}
        </Notice>
      )}
      {run?.stopped && <Notice type="warning">{L.stopped}</Notice>}
      {run?.error && (
        <Notice type="error" title={L.batchError}>
          {run.error}
        </Notice>
      )}
      {run?.rows.some((r) => r.blocked) && <Notice type="warning">{L.blockedHint}</Notice>}
      {run?.file && <Hint>{L.fileAlert}</Hint>}
    </div>
  )
  return (
    <>
      {editing && canStart && (
        <Setup
          env={env}
          allowed={allowed}
          onClose={() => edit(false)}
          onRun={(hosts, file) => {
            if (allowed()) {
              edit(false)
              start(hosts, file)
            }
          }}
        />
      )}
      {run && canStart ? (
        <Report
          dispatch={dispatch}
          rows={run.rows}
          busy={run.busy}
          recheck={recheck}
          actions={actions}
          progress={<Progress rows={run.rows} />}
          notices={notices}
        />
      ) : (
        <Panel>
          {/* 还没有结果：没有可筛的内容，不放工具栏；两个出路放在空态里，空态撑满卡片居中 */}
          {error && <Notice type="error">{error}</Notice>}
          {!canStart && <Notice>{I.hostReadRequired}</Notice>}
          <EmptyState
            title={msg.assets.nodes.inspection.empty}
            description={L.hostsIntro}
            action={actions}
          />
        </Panel>
      )}
    </>
  )
}
