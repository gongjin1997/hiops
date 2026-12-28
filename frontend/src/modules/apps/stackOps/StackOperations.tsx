// 堆栈详情的“堆栈运维”：每台主机每个检查项的最近结果，以及在整个堆栈上执行运维命令。
import type { StackOpsView, StackRecord } from '@/api/schema'

import { usePermissions } from '@/lib/auth'
import { productionConfirmMeta, useCurrentEnvironment } from '@/lib/env'
import { useAction } from '@/lib/query/action'
import { Link } from '@/lib/router'
import { versionHref } from '../versions/requests'
import { runStackChecks, useStackOps } from './requests'
import { Commands } from './Commands'
import L from './messages.json'
import {
  Button,
  type Column,
  DataTable,
  ErrorState,
  Hint,
  LOADED,
  Loading,
  Notice,
  SectionTitle,
  Status,
  Time,
  TIME_WIDTH,
  useConfirm,
} from '@/kit'

type Row = { key: string; host: string; name: string; type: string; status: string; at?: string }

const columns: Column<Row>[] = [
  { key: 'host', title: L.member, dataIndex: 'host', width: 200 },
  {
    key: 'name',
    title: L.item,
    render: (_, r) => (
      <span title={r.name}>
        {r.name} <Hint>{L.types[r.type as keyof typeof L.types]}</Hint>
      </span>
    ),
  },
  {
    key: 'status',
    title: L.state,
    width: 112,
    render: (_, r) => <Status domain="stackCheck" value={r.status} />,
  },
  { key: 'at', title: L.time, width: TIME_WIDTH, render: (_, r) => <Time value={r.at} /> },
]

const results = (view: StackOpsView): Row[] =>
  view.members.flatMap((member) =>
    view.statusChecks.map((check) => {
      const result = view.statusCheckResults.find(
        (r) => r.memberId === member.memberId && r.checkId === check.id,
      )
      return {
        key: member.memberId + '/' + check.id,
        host: member.hostName,
        name: check.name,
        type: check.checkType,
        status: view.checkState === 'running' ? 'running' : (result?.verdict ?? 'missing'),
        at: result?.checkedAt,
      }
    }),
  )

export function StackOperations({ env, stack }: { env: string; stack: StackRecord }) {
  const perms = usePermissions(env)
  const confirm = useConfirm()
  const prod = productionConfirmMeta(useCurrentEnvironment().env, env)
  const query = useStackOps(env, stack.id)
  const view = query.data
  const check = useAction(async () => {
    try {
      return await runStackChecks(env, stack.id, {
        expectedBinding: view?.checkBinding,
        expectedCheckSequence: view?.checkSequence,
        confirmEnvironment: prod.confirmEnvironment,
      })
    } finally {
      // 失败时也要重读：检查可能已经开始，或堆栈已经变了。
      await query.refetch()
    }
  })
  if (query.error && !view)
    return <ErrorState error={query.error} onRetry={() => void query.refetch()} />
  if (!view) return <Loading />
  const running = check.isPending || view.checkState === 'running'
  const start = async () => {
    if (
      !prod.isProd ||
      (await confirm({ title: L.checkConfirm, okText: L.checkNow, ...prod.confirmProps }))
    )
      check.mutate()
  }
  return (
    <div className="flex flex-col gap-4">
      {view.hasNewerOpsConfig && <Notice>{L.newer}</Notice>}
      {view.unavailableReason && <Notice type="warning">{view.unavailableReason}</Notice>}
      <SectionTitle
        extra={
          view.checkBinding &&
          perms.has('deploy.stackops:execute') && (
            <Button size="sm" loading={running} onClick={() => void start()}>
              {L.checkNow}
            </Button>
          )
        }
      >
        {L.status}
      </SectionTitle>
      {view.statusChecks.length ? (
        <>
          {running && <Notice>{L.running}</Notice>}
          {!running && view.checkState === 'unknown' && <Notice type="warning">{L.unknown}</Notice>}
          <DataTable
            variant="inset"
            noFoot
            columns={columns}
            data={results(view)}
            rowKey={(r) => r.key}
            query={LOADED}
            empty={{ title: L.noMembers }}
          />
        </>
      ) : (
        <Notice
          action={
            perms.has('deploy.template:read') && (
              <Link to={versionHref(env, view.templateId, view.templateVersion) + '?tab=ops'}>
                {L.open}
              </Link>
            )
          }
        >
          {L.emptyChecks}
        </Notice>
      )}
      {view.commands.length > 0 && <Commands env={env} view={view} onChanged={query.refetch} />}
    </div>
  )
}
