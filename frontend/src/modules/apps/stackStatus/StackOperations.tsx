import { Link } from '@/lib/router'
import { msg } from '@/i18n'
import { middleEllipsis } from '@/lib/format'
import { labelOf } from '@/lib/status'
import type { StackRecord } from '@/api/schema'
import { useOpsAccess, type Context } from './access'
import { useOperations } from './useOperations'
import { CommandJobs } from './jobs/CommandJobs'
import { stateOf, type Row } from './model'
import L from './messages.json'
import {
  Button,
  type Column,
  DataTable,
  Hint,
  LOADED,
  Loading,
  Notice,
  SectionTitle,
  StatusDot,
  Tag,
  Time,
  TIME_WIDTH,
} from '@/kit'

const D = msg.apps.stacks.detailPage
const types = msg.apps.editor.ops.checkTypes
const columns: Column<Row>[] = [
  {
    key: 'host',
    title: L.hostMember,
    width: 184,
    ellipsis: true,
    render: (_, r) => {
      const host = r.host || msg.common.empty
      const member = r.member ? middleEllipsis(r.member, 8, 4) : ''
      return (
        <span title={r.member ? `${host} (${r.member})` : host}>
          <span>{host}</span>
          {member ? (
            <>
              {' '}
              <Hint>{member}</Hint>
            </>
          ) : null}
        </span>
      )
    },
  },
  {
    key: 'check',
    title: L.check,
    ellipsis: true,
    render: (_, r) => {
      const kind = r.type ? labelOf(types, r.type, 'apps.checkType') : ''
      return (
        <span title={kind ? `${r.name} (${kind})` : r.name}>
          <span>{r.name}</span>
          {kind ? (
            <>
              {' '}
              <Hint>{kind}</Hint>
            </>
          ) : null}
        </span>
      )
    },
  },
  {
    key: 'state',
    title: L.state,
    width: 112,
    render: (_, r) => {
      const status = stateOf(r)
      return <StatusDot tone={status.tone}>{status.label}</StatusDot>
    },
  },
  {
    key: 'checked',
    title: L.time,
    width: TIME_WIDTH,
    render: (_, r) => (r.at ? <Time value={r.at} /> : msg.common.empty),
  },
]

export function StackOperations({
  env,
  id,
  stack,
}: {
  env: string
  id: string
  stack: StackRecord
}) {
  const access = useOpsAccess(env, id, stack)
  if (!access) return <Notice type="warning">{L.denied}</Notice>
  return <Panel key={access.scope} access={access} />
}

function Panel({ access }: { access: Context }) {
  const {
    view,
    problem,
    pending,
    notice,
    verify,
    refresh,
    check,
    command,
    job,
    commandError,
    lookup,
  } = useOperations(access)
  if (problem)
    return (
      <Notice
        type="warning"
        action={
          <Button variant="outline" onClick={() => void refresh()}>
            {L.refresh}
          </Button>
        }
      >
        {problem}
      </Notice>
    )
  if (!view) return <Loading />
  return (
    <div className="flex flex-col gap-4">
      {view.newer && <Notice>{D.opsNewerHint}</Notice>}
      <SectionTitle
        extra={
          <div className="flex flex-wrap items-center gap-2">
            <Button variant="outline" size="sm" disabled={!!pending} onClick={() => void refresh()}>
              {verify ? L.verify : L.refresh}
            </Button>
            {view.hasChecks && access.execute && view.ready && (
              <Button
                size="sm"
                disabled={!!pending || verify || view.state === 'running'}
                loading={pending === 'check'}
                onClick={() => void check()}
              >
                {D.opsCheckNow}
              </Button>
            )}
          </div>
        }
      >
        {D.opsStatusTitle}
      </SectionTitle>
      {view.version && (
        <div className="flex flex-wrap items-center gap-2">
          <Tag>{view.version}</Tag>
          <Hint>{access.stack.name}</Hint>
        </div>
      )}
      {notice && <Notice type="warning">{notice}</Notice>}
      {!view.verified && !view.commandReady && !view.hasChecks && (
        <Notice type="warning">{L.unavailable}</Notice>
      )}
      {!view.hasChecks ? (
        <Notice action={view.link && <Link to={view.link}>{L.open}</Link>}>{L.empty}</Notice>
      ) : (
        <>
          {view.stale && <Notice type="warning">{L.stale}</Notice>}
          {!view.ready && <Notice type="warning">{L.noTarget}</Notice>}
          {view.state === 'running' && <Notice>{L.busy}</Notice>}
          {view.state === 'unknown' && (
            <Notice type="warning">{view.terminal ? L.mixed : L.uncertain}</Notice>
          )}
          {!!view.rows.length && (
            <DataTable
              variant="inset"
              noFoot
              columns={columns}
              data={view.rows}
              rowKey={(r) => r.key}
              query={LOADED}
              empty={{ title: L.missing }}
            />
          )}
        </>
      )}
      {!!view.commands.length && (
        <CommandJobs
          access={access}
          view={view}
          pending={pending}
          run={command}
          job={job}
          error={commandError}
          lookup={lookup}
        />
      )}
    </div>
  )
}
