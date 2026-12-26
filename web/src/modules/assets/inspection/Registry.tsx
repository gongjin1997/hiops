// 登记概况：节点心跳的一次快照。
import { useState } from 'react'
import { Download } from 'lucide-react'
import { msg } from '@/i18n'
import {
  Button,
  DataTable,
  EmptyState,
  Hint,
  LOADED,
  Mono,
  Notice,
  SectionTitle,
  StatusDot,
  Switch,
} from '@/kit'
import { saveCsv } from '@/lib/download'
import { formatTime } from '@/lib/format'
import { statusOf } from '@/lib/status'
import type { InspectReport } from '../api'
import H from './messages.json'
import I from './registry.json'
import type { useRegistry } from './useRegistry'

const INS = msg.assets.nodes.inspection

function inspectNodeStatus(status: string) {
  const known = Object.hasOwn(INS.status, status)
  return {
    tone: statusOf('agent', known ? status : undefined).tone,
    label: known ? INS.status[status]! : I.unknown,
  }
}

export function Registry({ inspect }: { inspect: ReturnType<typeof useRegistry> }) {
  const [onlyBad, setOnlyBad] = useState(false)
  const report = inspect.report
  const nodeRows = (report?.nodeFindings ?? []).filter((n) => !onlyBad || n.status !== 'online')
  const nodesId = 'inspection-nodes'

  const exportCsv = () => {
    if (!report?.nodeFindings.length || !inspect.allowed()) return
    saveCsv(
      INS.exportFile,
      [INS.cols.name, INS.cols.address, INS.cols.target, INS.cols.status, INS.cols.detail],
      report.nodeFindings.map((n) => [
        n.name,
        n.address,
        n.targetEnvironment,
        inspectNodeStatus(n.status).label,
        n.detail,
      ]),
    )
  }
  return (
    <div className="flex flex-col gap-4">
      <div className="flex flex-wrap items-center gap-2">
        <Button loading={inspect.pending} onClick={() => inspect.start()}>
          {inspect.pending ? INS.running : INS.start}
        </Button>
        {report && (
          <span className="text-muted-foreground">
            {INS.inspectedAt(formatTime(report.inspectedAt))}
          </span>
        )}
      </div>
      <Hint>{I.scope}</Hint>
      {inspect.error && <Notice type="error">{inspect.error}</Notice>}
      {!report && !inspect.pending && !inspect.error && (
        <EmptyState title={H.overviewEmpty} description={H.overviewIntro} />
      )}
      {report && (
        <>
          <div className="flex flex-wrap items-center justify-between gap-3">
            <span className="font-medium">
              {H.summaryTotal} · {H.nodeTotal} {report.nodeTotal} · {H.active} {report.onlineTotal}
            </span>
            <div className="flex flex-wrap items-center gap-2">
              <Button
                variant="outline"
                size="sm"
                disabled={inspect.page === 1}
                onClick={inspect.previous}
              >
                {msg.common.prevPage}
              </Button>
              <span>
                {H.page} {inspect.page}
              </span>
              <Button
                variant="outline"
                size="sm"
                disabled={!report.nextCursor}
                onClick={inspect.next}
              >
                {msg.common.nextPage}
              </Button>
            </div>
          </div>
          <section aria-labelledby={nodesId}>
            <SectionTitle
              id={nodesId}
              extra={
                !!report.nodeFindings.length && (
                  <div className="flex flex-wrap items-center gap-2">
                    <Switch
                      aria-label={INS.onlyBad}
                      size="sm"
                      checked={onlyBad}
                      onChange={setOnlyBad}
                    />
                    <span className="text-muted-foreground">{INS.onlyBad}</span>
                    <Button variant="outline" size="sm" onClick={exportCsv}>
                      <Download aria-hidden />
                      {H.exportPage}
                    </Button>
                  </div>
                )
              }
            >
              {INS.nodesTitle}
            </SectionTitle>
            <DataTable<InspectReport['nodeFindings'][number]>
              variant="inset"
              rowKey={(r) => r.nodeId}
              columns={[
                {
                  key: 'name',
                  title: INS.cols.name,
                  ellipsis: true,
                  render: (_, r) => <span className="font-semibold">{r.name}</span>,
                },
                {
                  key: 'addr',
                  title: INS.cols.address,
                  width: 132,
                  render: (_, r) => <Mono>{r.address}</Mono>,
                },
                {
                  key: 'target',
                  title: INS.cols.target,
                  width: 112,
                  render: (_, r) => r.targetEnvironment || msg.common.empty,
                },
                {
                  key: 'st',
                  title: INS.cols.status,
                  width: 96,
                  render: (_, r) => {
                    const st = inspectNodeStatus(r.status)
                    return <StatusDot tone={st.tone}>{st.label}</StatusDot>
                  },
                },
                {
                  key: 'detail',
                  title: INS.cols.detail,
                  ellipsis: true,
                  render: (_, r) => <span title={r.detail}>{r.detail || msg.common.empty}</span>,
                },
              ]}
              data={nodeRows}
              query={LOADED}
              empty={{ title: report.totalNodes ? I.noProblems : I.emptyNodes }}
            />
          </section>
        </>
      )}
    </div>
  )
}
