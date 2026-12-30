import { useSectionPanel } from '@/lib/env/useSectionPanel'
import { useMemo, useState } from 'react'
import { hueOf } from '@/lib/kind'
import { Link } from '@/lib/router'

import { planServices } from '../planLinks'
import { msg } from '@/i18n'
import { useMe, useNavigation } from '@/lib/auth'
import { envHref, useEnvironments, useRequiredEnvId } from '@/lib/env'
import { useDisplayedPage, useListState } from '@/lib/list'
import { enc } from '@/lib/request/client'
import { labelOf } from '@/lib/status'
import { isApiError } from '@/lib/request/errors'
import { useLedger, useLedgerReport, useLedgerSystemEnvironments, type LedgerEntry } from '../api'
import {
  acceptanceSignoffItems,
  AcceptanceReportExportButton,
  AcceptanceReportSnapshot,
} from '../sections/AcceptanceReportSnapshot'
import { acceptanceVersion } from '../util'
import { access, buildEnvironmentDisplayMap, type Access, type EnvironmentDisplay } from './model'
import M from './messages.json'
import s from '../delivery.module.css'
import {
  Button,
  type Column,
  CopyText,
  DataTable,
  DescriptionList,
  FormDrawer,
  Loading,
  Mono,
  NameLink,
  Notice,
  PageLoading,
  Panel,
  PaneSection,
  Person,
  Segmented,
  StatusDot,
  Tag,
  Time,
  TIME_WIDTH,
  Toolbar,
  type ToolbarProps,
} from '@/kit'

const D = msg.delivery
const G = D.ledger
const options = Object.entries(D.scenario).map(([value, label]) => ({ value, label }))
const denied = (error: unknown) =>
  isApiError(error) && (error.status === 401 || error.status === 403)

/** 交付台账（页面设计「交付台账」）：交付管理下单独的菜单项，一张填满的列表卡片。 */
export function LedgerPage() {
  const env = useRequiredEnvId()
  const panel = useSectionPanel(env, 'delivery.projects', 'ledger')
  return (
    <Panel padding="none" {...panel}>
      <Ledger env={env} />
    </Panel>
  )
}

export function Ledger({ env }: { env: string }) {
  const me = useMe()
  const nav = useNavigation(env)
  const session = !me.error && !nav.error && access(env, me.data, nav.data)
  if (me.isLoading || nav.isLoading) return <PageLoading />
  if (!session)
    return (
      <Notice
        type="warning"
        action={
          <Button
            variant="outline"
            onClick={() => {
              void me.refetch()
              void nav.refetch()
            }}
          >
            {msg.common.retry}
          </Button>
        }
      >
        {M.access}
      </Notice>
    )
  return <LedgerTable key={session.key} session={session} />
}

function LedgerTable({ session }: { session: Access }) {
  const list = useListState({ filterKeys: ['scenario'] })
  const [global, setGlobal] = useState(false)
  const all = session.platform && global
  const filters = { all, q: list.q.trim(), scenario: list.filters.scenario ?? '' }
  const identity = JSON.stringify(filters)
  const [position, setPosition] = useState<{ identity: string; cursors: string[] }>({
    identity,
    cursors: [],
  })
  const [selected, setSelected] = useState<string>()
  // 查询条件也能通过浏览器前进后退改变。游标只属于取得它的那组条件。
  const cursors = position.identity === identity ? position.cursors : []
  if (position.identity !== identity) {
    setPosition({ identity, cursors: [] })
    setSelected(undefined)
  }
  const query = useLedger(session, filters, cursors)
  const page =
    !query.error && !query.isFetching && query.isFetchedAfterMount ? query.data : undefined
  const display = useDisplayedPage(
    JSON.stringify([session.key, all]),
    page,
    query.isFetching && !query.error,
  )
  const row = page?.items.find((item) => item.id === selected)
  const envs = useEnvironments()
  const visibleEnvs = envs.isSuccess ? envs.data : undefined
  const missingEnv =
    all &&
    session.platform &&
    !envs.isLoading &&
    !!display?.items.some((item) => !visibleEnvs?.some((e) => e.id === item.envId))
  const sysEnvs = useLedgerSystemEnvironments(session, missingEnv)
  const envMap = useMemo(
    () =>
      buildEnvironmentDisplayMap([
        visibleEnvs,
        all && session.platform && !sysEnvs.error ? sysEnvs.data : undefined,
      ]),
    [visibleEnvs, all, session.platform, sysEnvs.data, sysEnvs.error],
  )
  const envLoading = envs.isLoading || (missingEnv && sysEnvs.isFetching)
  const renderEnv = (envId: string) => renderEnvironmentCell(envId, envMap, envLoading)
  const move = (next: string[]) => {
    setSelected(undefined)
    setPosition({ identity, cursors: next })
  }
  const refresh = () => {
    setSelected(undefined)
    void query.refetch()
  }
  const cursorError =
    (isApiError(query.error) &&
      query.error.status === 400 &&
      query.error.fieldErrors.some((f) => f.field === 'cursor')) ||
    query.error?.message === M.invalidCursor

  // 首列是这次交付（工程名，点开看验收报告）；1280 宽下本环境与全部环境默认列均不横溢，报告摘要默认隐藏
  const ledgerCols: Column<LedgerEntry>[] = [
    {
      key: 'proj',
      title: G.cols.project,
      ellipsis: true,
      render: (_, r) => (
        <NameLink disabled={!page} onClick={() => setSelected(r.id)}>
          {r.projectName || r.projectId}
        </NameLink>
      ),
    },
    {
      key: 'product',
      title: G.cols.product,
      dataIndex: 'product',
      width: all ? 96 : 120,
      ellipsis: true,
    },
    {
      key: 'ver',
      title: G.cols.version,
      width: all ? 80 : 112,
      render: (_, r) => <Mono>{r.version}</Mono>,
    },
    {
      key: 'sc',
      title: G.cols.scenario,
      width: 92,
      render: (_, r) => (
        <Tag hue={hueOf('action', r.scenario)}>
          {labelOf(D.scenario, r.scenario, 'delivery.scenario')}
        </Tag>
      ),
    },
    ...(all
      ? [
          {
            key: 'env',
            title: G.cols.env,
            width: 132,
            ellipsis: true,
            render: (_: unknown, r: LedgerEntry) => renderEnv(r.envId),
          },
        ]
      : []),
    {
      key: 'by',
      title: G.cols.acceptedBy,
      width: all ? 96 : 112,
      ellipsis: true,
      render: (_, r) => <Person name={r.acceptedBy} />,
    },
    {
      key: 'at',
      title: G.cols.acceptedAt,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.acceptedAt} />,
    },
    {
      key: 'dig',
      title: G.cols.report,
      width: 164,
      showFrom: 1360,
      render: (_, r) => <CopyText value={r.reportDigest} />,
    },
    {
      key: 'sig',
      title: G.cols.signed,
      width: 164,
      ellipsis: true,
      render: (_, r) =>
        r.signedBy ? (
          <StatusDot tone="success">
            <span className={s.sigText} title={G.signedBy(r.signedBy)}>
              {G.signedBy(r.signedBy)}
            </span>
          </StatusDot>
        ) : (
          <span className="text-muted-foreground">{G.notSigned}</span>
        ),
    },
  ]

  const toolbar: ToolbarProps = {
    search: { value: list.q, onChange: list.setQ, placeholder: M.search },
    filters: [
      {
        key: 'scenario',
        label: D.list.scenario,
        value: filters.scenario,
        onChange: (v) => list.setFilter('scenario', v),
        options,
      },
    ],
    filtered: list.filtered,
    onReset: list.reset,
    updatedAt: page ? query.dataUpdatedAt : undefined,
    onRefresh: refresh,
    refreshing: query.isFetching,
    tools: session.platform && (
      <Segmented
        aria-label={G.scope}
        value={all ? 'all' : 'env'}
        onChange={(value) => setGlobal(value === 'all')}
        options={[
          { value: 'env', label: G.scopeEnv },
          { value: 'all', label: G.scopeAll },
        ]}
      />
    ),
  }
  return (
    <>
      {query.error && !query.isFetching ? (
        <>
          <Toolbar {...toolbar} />
          <PaneSection>
            <Notice
              type={denied(query.error) ? 'warning' : 'error'}
              action={
                <div className="flex flex-wrap items-center gap-2">
                  {all && (
                    <Button variant="outline" onClick={() => setGlobal(false)}>
                      {M.local}
                    </Button>
                  )}
                  {cursors.length > 0 && (
                    <Button variant="outline" onClick={() => move([])}>
                      {M.first}
                    </Button>
                  )}
                  {(!cursorError || !cursors.length) && (
                    <Button variant="outline" onClick={refresh}>
                      {msg.common.retry}
                    </Button>
                  )}
                </div>
              }
            >
              {denied(query.error) ? M.denied : cursorError ? M.invalidCursor : M.failed}
            </Notice>
          </PaneSection>
        </>
      ) : (
        <DataTable<LedgerEntry>
          id="delivery.ledger"
          toolbar={toolbar}
          variant="bare"
          columns={ledgerCols}
          data={display?.items}
          rowKey={(r) => r.id}
          query={{ ...query, isLoading: !page, error: null }}
          empty={{ title: G.empty, description: M.emptyHint }}
          noMatch={list.filtered && { title: M.none, onClear: list.reset }}
          cursor={{
            hasPrev: !!page && !!cursors.length,
            hasNext: !!page?.nextCursor,
            onPrev: () => move(cursors.slice(0, -1)),
            onNext: () => {
              if (page?.nextCursor) move([...cursors, page.nextCursor])
            },
          }}
        />
      )}
      {row && (
        <LedgerReport
          key={row.id}
          session={session}
          all={all}
          row={row}
          envMap={envMap}
          envLoading={envLoading}
          close={() => setSelected(undefined)}
        />
      )}
    </>
  )
}

function renderEnvironmentCell(
  envId: string,
  envMap: Map<string, EnvironmentDisplay>,
  loading: boolean,
) {
  const hit = envMap.get(envId)
  if (hit) return <span title={hit.title}>{hit.label}</span>
  if (loading) return msg.common.empty
  return (
    <span className="text-muted-foreground" title={M.unknownEnvHint}>
      {M.unknownEnv}
    </span>
  )
}

function LedgerReport({
  session,
  all,
  row,
  envMap,
  envLoading,
  close,
}: {
  session: Access
  all: boolean
  row: LedgerEntry
  envMap: Map<string, EnvironmentDisplay>
  envLoading: boolean
  close: () => void
}) {
  const query = useLedgerReport(session, all, row)
  const report =
    !query.error && !query.isFetching && query.isFetchedAfterMount ? query.data : undefined
  return (
    <FormDrawer open readOnly size={720} title={D.accept.report} onClose={close} onSubmit={close}>
      {query.error && !query.isFetching ? (
        <Notice
          type="warning"
          action={
            <Button variant="outline" onClick={() => void query.refetch()}>
              {msg.common.retry}
            </Button>
          }
        >
          {denied(query.error) ? M.reportDenied : M.reportFailed}
        </Notice>
      ) : !report ? (
        <Loading />
      ) : (
        <div className="flex flex-col gap-4">
          <div className="flex flex-wrap items-center justify-between gap-3">
            <div className="flex flex-wrap items-center gap-3">
              <Link
                to={envHref(report.envId, `delivery/projects/${enc(report.projectId)}/accept`)}
                className="underline decoration-foreground/30 underline-offset-4 hover:decoration-foreground"
              >
                {D.accept.openProject}
              </Link>
              <Link
                to={planServices(
                  report.envId,
                  'instances',
                  report.versionId,
                  report.snapshot?.items,
                )}
                className="underline decoration-foreground/30 underline-offset-4 hover:decoration-foreground"
              >
                {D.accept.openCatalog}
              </Link>
            </div>
            <AcceptanceReportExportButton env={report.envId} projectId={report.projectId} />
          </div>
          <DescriptionList
            columns={2}
            items={[
              { label: G.cols.env, value: renderEnvironmentCell(report.envId, envMap, envLoading) },
              {
                label: G.cols.project,
                value: row.projectName || report.snapshot?.projectName || report.projectId,
              },
              { label: M.projectId, value: <CopyText value={report.projectId} /> },
              { label: M.reportId, value: <CopyText value={report.id} /> },
              { label: G.cols.product, value: report.product },
              {
                label: G.cols.scenario,
                value: labelOf(D.scenario, report.scenario, 'delivery.scenario'),
              },
              {
                label: D.accept.reportVersion,
                value: <Mono>{acceptanceVersion(report)}</Mono>,
                span: 'all',
              },
              report.manifestDigest
                ? {
                    label: D.accept.manifestDigest,
                    value: <CopyText value={report.manifestDigest} />,
                  }
                : false,
              report.planDigest
                ? { label: D.accept.planDigest, value: <CopyText value={report.planDigest} /> }
                : false,
              { label: D.accept.reportDigest, value: <CopyText value={report.reportDigest} /> },
              report.executor
                ? { label: D.accept.executor, value: <Person name={report.executor} /> }
                : false,
              { label: D.accept.acceptedBy, value: <Person name={report.acceptedBy} /> },
              { label: D.accept.acceptedAt, value: <Time value={report.acceptedAt} /> },
              ...acceptanceSignoffItems(report),
            ]}
          />
          <AcceptanceReportSnapshot env={report.envId} report={report} showWaivers />
        </div>
      )}
    </FormDrawer>
  )
}
