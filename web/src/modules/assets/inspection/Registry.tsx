// 登记概况：Go Agent 心跳和 Salt 主控登记的一次快照。计数写成描述列表，两张明细表不画框。
import { useState } from 'react'
import { Download } from 'lucide-react'
import { msg } from '@/i18n'
import {
  Button,
  DataTable,
  DescriptionList,
  EmptyState,
  Hint,
  LOADED,
  Mono,
  Notice,
  SectionTitle,
  Status,
  StatusDot,
  Switch,
} from '@/kit'
import { saveCsv } from '@/lib/download'
import { formatTime } from '@/lib/format'
import { statusOf } from '@/lib/status'
import type { InspectReport } from '../api'
import H from './messages.json'
import I from './registry.json'
import { masterLimit, nodeLimit, type useRegistry } from './useRegistry'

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
  const masterRows = report?.masterFindings ?? []
  const nodesId = 'inspection-nodes'
  const mastersId = 'inspection-masters'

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
  const paged = report?.nodeTotal !== undefined
  return (
    <div className="flex flex-col gap-4">
      <div className="flex flex-wrap items-center gap-2">
        <Button loading={inspect.pending} onClick={() => inspect.start()}>
          {inspect.pending ? INS.running : INS.start}
        </Button>
        {report && (
          <span className="text-muted-foreground">
            {report.inspectedAt ? INS.inspectedAt(formatTime(report.inspectedAt)) : I.noTime}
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
          {paged && (
            <div className="flex flex-wrap items-center justify-between gap-3">
              <span className="font-medium">
                {H.summaryTotal} · {H.nodeTotal} {report.nodeTotal} · {H.active}{' '}
                {report.onlineTotal} · {H.masterTotal} {report.masterTotal}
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
          )}
          {!paged && (report.totalNodes >= nodeLimit || report.saltMasters >= masterLimit) && (
            <Notice type="warning">
              {report.totalNodes >= nodeLimit && <div>{I.nodeLimit}</div>}
              {report.saltMasters >= masterLimit && <div>{I.masterLimit}</div>}
            </Notice>
          )}
          <DescriptionList
            columns={2}
            items={[
              {
                label: paged ? H.summaryPage : I.online,
                value: `${report.onlineNodes} / ${report.totalNodes}`,
                hint: I.nodeScope,
              },
              {
                label: paged ? H.summaryMasterPage : I.masters,
                value: report.saltMasters,
                hint: I.masterScope,
              },
              { label: I.bindings, value: report.saltBindings, hint: I.notProbed },
              { label: I.files, value: report.managedFiles, hint: I.notVerified },
            ]}
          />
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
                      {paged ? H.exportPage : I.export}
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
          <section aria-labelledby={mastersId}>
            <SectionTitle id={mastersId}>{INS.mastersTitle}</SectionTitle>
            <DataTable<InspectReport['masterFindings'][number]>
              variant="inset"
              rowKey={(r) => String(r.id)}
              columns={[
                {
                  key: 'ep',
                  title: INS.cols.endpoint,
                  ellipsis: true,
                  render: (_, r) => <Mono>{r.endpoint}</Mono>,
                },
                {
                  key: 'addr',
                  title: INS.cols.address,
                  width: 132,
                  render: (_, r) => <Mono>{r.address}</Mono>,
                },
                {
                  key: 'run',
                  title: INS.cols.running,
                  width: 112,
                  render: (_, r) => <Status domain="saltMaster" value={r.running || r.status} />,
                },
                {
                  key: 'detail',
                  title: INS.cols.detail,
                  ellipsis: true,
                  render: (_, r) => <span title={r.detail}>{r.detail || msg.common.empty}</span>,
                },
              ]}
              data={masterRows}
              query={LOADED}
              empty={{ title: I.emptyMasters }}
            />
          </section>
        </>
      )}
    </div>
  )
}
