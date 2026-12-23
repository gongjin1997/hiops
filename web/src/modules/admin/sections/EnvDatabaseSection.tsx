import { useEffect, useRef, useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'

import { Plus } from 'lucide-react'
import { msg } from '@/i18n'
import { authKeys } from '@/lib/auth'
import { usePageCrumbs } from '@/lib/page/meta'
import { isApiError } from '@/lib/request/errors'
import {
  databases,
  initialFields,
  receiptFor,
  requestError,
  sslOptions,
  type Receipt,
  type Summary,
} from '../databaseConnections'
import D from '../databaseMessages.json'
import { DatabaseEditor } from './DatabaseEditor'
import {
  Button,
  type Column,
  ConfirmProvider,
  CopyText,
  DataTable,
  DescriptionList,
  ErrorState,
  FormDrawer,
  Loading,
  NameLink,
  Notice,
  RowActions,
  StatusDot,
  Time,
  TIME_WIDTH,
  toast,
} from '@/kit'

export interface DatabaseAccess {
  actor: string
  write: boolean
}
export interface DatabaseEnvironment {
  id: string
  name: string
  class: string
}
interface Props {
  env: DatabaseEnvironment
  access: DatabaseAccess
  standalone?: boolean
}
type Panel = { mode: 'new' } | { mode: 'edit' | 'view'; item: Summary }
type Attempt = { row: Summary; busy?: boolean; result?: Receipt; error?: string }

function MemberCrumbs({ name }: { name: string }) {
  usePageCrumbs([{ label: name }, { label: D.title }])
  return null
}

function Status({ result }: { result?: Receipt }) {
  if (!result) return <StatusDot tone="neutral">{D.untested}</StatusDot>
  return result.status === 'success' ? (
    <StatusDot tone="success">{D.passed}</StatusDot>
  ) : (
    <StatusDot tone="error">{D.failed}</StatusDot>
  )
}

function TestReceipt({ result, name }: { result: Receipt; name?: string }) {
  return (
    <Notice
      type={result.status === 'success' ? 'success' : 'error'}
      title={name && <span className="[overflow-wrap:anywhere]">{name}</span>}
    >
      {result.message} <Time value={result.time} />{' '}
      <span className="whitespace-nowrap">
        {D.request} <CopyText value={result.requestId} />
      </span>
    </Notice>
  )
}

export function EnvDatabaseSection({ env, access: { actor, write }, standalone }: Props) {
  const client = useQueryClient()
  const [q, setQ] = useState('')
  const [cursors, setCursors] = useState<string[]>([])
  const cursor = cursors.at(-1) ?? ''
  const [panel, setPanel] = useState<Panel>()
  const [attempt, setAttempt] = useState<Attempt>()
  const operation = useRef<AbortController | null>(null)
  useEffect(() => () => operation.current?.abort(), [])
  const prefix = [env.id, 'database-connections', actor, write]
  const list = useQuery({
    queryKey: [...prefix, q, cursor],
    queryFn: ({ signal }) => databases.list(env.id, q, cursor, signal),
    gcTime: 0,
  })
  const next = list.data?.nextCursor
  const busy = !!attempt?.busy
  const close = () => setPanel(undefined)
  const refresh = () => client.invalidateQueries({ queryKey: prefix })
  const denied = () => {
    close()
    setAttempt(undefined)
    void client.invalidateQueries({ queryKey: authKeys.navigation(env.id) })
    void refresh()
    void toast.error(D.denied)
  }
  const reset = (search: string, pages: string[] = []) => {
    setQ(search.trim())
    setCursors(pages)
    if (!busy) setAttempt(undefined)
  }

  async function test(row: Summary, reread = false) {
    if (!write || operation.current) return
    const action = new AbortController()
    operation.current = action
    setAttempt({ row, busy: true })
    try {
      let receipt: Receipt | undefined
      if (!reread) {
        try {
          receipt = await databases.test(env.id, row, action.signal)
        } catch (e) {
          if (action.signal.aborted || (isApiError(e) && e.status > 0 && e.status < 500)) throw e
        }
      }
      if (action.signal.aborted) return
      // 请求中断时只回读已保存的结果，不重复测试，也不把旧回执算作本次结果。
      if (!receipt?.requestId) {
        const detail = await databases.detail(env.id, row.id, action.signal)
        if (action.signal.aborted) return
        if (detail.revision !== row.revision) {
          setAttempt({ row, error: D.conflict })
          return
        }
        const latest = receiptFor(detail)
        if (latest?.requestId !== row.lastTest?.requestId) receipt = latest
      }
      setAttempt(
        receipt?.requestId && receipt.revision === row.revision
          ? { row, result: receipt }
          : { row, error: D.unconfirmed },
      )
    } catch (e) {
      if (action.signal.aborted) return
      if (isApiError(e) && e.status === 403) denied()
      else setAttempt({ row, error: requestError(e, D.unconfirmed) })
    } finally {
      operation.current = null
      if (!action.signal.aborted) void refresh()
    }
  }

  const rows = list.error ? undefined : list.data?.items
  const sameRow = (r: Summary) => attempt?.row.id === r.id && attempt.row.revision === r.revision
  const active = rows?.find(sameRow)
  const columns: Column<Summary>[] = [
    {
      key: 'name',
      title: D.name,
      render: (_, r) => (
        <span title={r.name}>
          <NameLink onClick={() => setPanel({ mode: 'view', item: r })}>{r.name}</NameLink>
        </span>
      ),
    },
    { key: 'dbname', title: D.dbname, dataIndex: 'dbname', width: 130 },
    {
      key: 'status',
      title: D.recent,
      width: 116,
      render: (_, r) =>
        sameRow(r) && busy ? (
          <StatusDot tone="processing">{D.testing}</StatusDot>
        ) : sameRow(r) && attempt?.error === D.unconfirmed ? (
          <StatusDot tone="warning">{D.waiting}</StatusDot>
        ) : (
          <Status result={receiptFor(r)} />
        ),
    },
    {
      key: 'time',
      title: D.time,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={receiptFor(r)?.time} />,
    },
    ...(write
      ? [
          {
            key: 'ops',
            title: D.options,
            width: 132,
            render: (_: unknown, r: Summary) => (
              <RowActions
                actions={[
                  {
                    key: 'edit',
                    label: msg.admin.common.edit,
                    disabled: busy,
                    disabledReason: D.testing,
                    onClick: () => setPanel({ mode: 'edit', item: r }),
                  },
                  {
                    key: 'test',
                    label: D.test,
                    disabled: busy,
                    disabledReason: D.testing,
                    onClick: () => void test(r),
                  },
                ]}
              />
            ),
          },
        ]
      : []),
  ]

  return (
    <>
      {standalone && <MemberCrumbs name={env.name} />}
      <DataTable<Summary>
        id="admin.envDatabases"
        variant="bare"
        toolbar={{
          search: { value: q, onChange: reset, placeholder: D.search, width: 240 },
          onRefresh: () => {
            setAttempt(busy ? attempt : undefined)
            void list.refetch()
          },
          refreshing: list.isFetching,
          actions: write && (
            <Button disabled={busy || !!list.error} onClick={() => setPanel({ mode: 'new' })}>
              <Plus aria-hidden />
              {D.add}
            </Button>
          ),
        }}
        notice={
          attempt?.result &&
          active &&
          receiptFor(active)?.requestId === attempt.result.requestId ? (
            <TestReceipt name={active.name} result={attempt.result} />
          ) : attempt?.error && (active || attempt.error === D.conflict) ? (
            <Notice
              type="warning"
              title={attempt.row.name}
              action={
                attempt.error === D.unconfirmed && (
                  <Button variant="link" onClick={() => void test(attempt.row, true)}>
                    {D.refresh}
                  </Button>
                )
              }
            >
              {attempt.error}
            </Notice>
          ) : undefined
        }
        ariaLabel={D.title}
        columns={columns}
        query={list}
        data={rows}
        rowKey={(r) => r.id}
        empty={{ title: D.empty, description: write ? D.first : D.readOnly }}
        noMatch={q ? { title: D.noMatch, onClear: () => reset('') } : false}
        cursor={{
          hasPrev: !!cursor,
          hasNext: !!next,
          onPrev: () => reset(q, cursors.slice(0, -1)),
          onNext: () => next && reset(q, [...cursors, next]),
        }}
      />
      {panel && !list.error && (
        <ConfirmProvider>
          <ConnectionPanel
            key={panel.mode === 'new' ? panel.mode : panel.mode + panel.item.id}
            env={env}
            actor={actor}
            write={write}
            panel={panel}
            onClose={close}
            onDenied={denied}
            onSaved={(item) => {
              reset('')
              void refresh()
              void toast.success(D.saved)
              setPanel({ mode: 'view', item })
            }}
          />
        </ConfirmProvider>
      )}
    </>
  )
}

interface PanelProps {
  env: DatabaseEnvironment
  actor: string
  write: boolean
  panel: Panel
  onClose: () => void
  onDenied: () => void
  onSaved: (row: Summary) => void
}

function ConnectionPanel({ env, actor, write, panel, onClose, onDenied, onSaved }: PanelProps) {
  const item = panel.mode === 'new' ? undefined : panel.item
  const id = item?.id ?? ''
  const query = useQuery({
    queryKey: [env.id, 'database-detail', actor, id, item?.revision, panel.mode],
    staleTime: 0,
    refetchOnMount: 'always',
    queryFn: ({ signal }) => databases.detail(env.id, id, signal),
    enabled: write && !!id,
    retry: false,
    gcTime: 0,
  })
  const detail = !query.error && !query.isFetching && write ? query.data : undefined
  if (write && (panel.mode === 'new' || (panel.mode === 'edit' && detail))) {
    return (
      <DatabaseEditor
        env={env}
        original={detail}
        onClose={onClose}
        onSaved={onSaved}
        onDenied={onDenied}
      />
    )
  }
  const row = write ? detail : item
  const result = row && receiptFor(row)
  const values = initialFields(detail)
  return (
    <FormDrawer
      open
      readOnly
      size={480}
      title={write ? D.detail : D.summary}
      onClose={onClose}
      onSubmit={onClose}
    >
      {query.error ? (
        <ErrorState error={query.error} onRetry={() => void query.refetch()} />
      ) : !row ? (
        <Loading />
      ) : (
        <div className="flex flex-col gap-4">
          <DescriptionList
            columns={2}
            items={[
              { label: D.environment, value: env.name },
              { label: D.name, value: row.name },
              { label: D.dbname, value: row.dbname },
              { label: D.revision, value: row.revision },
              detail && { label: D.host, value: detail.host },
              detail && { label: D.port, value: detail.port },
              detail && { label: D.username, value: detail.username },
              { label: D.password, value: row.hasPassword ? D.set : D.unset },
              detail && {
                label: D.sslmode,
                value: sslOptions.find((s) => s.value === values.sslmode)?.label ?? values.sslmode,
              },
              detail && { label: D.timeout, value: values.connect_timeout ?? D.default },
              detail && { label: D.schema, value: values.currentSchema ?? D.default },
              { label: D.recent, value: <Status result={result} /> },
            ]}
          />
          {result && <TestReceipt result={result} />}
        </div>
      )}
    </FormDrawer>
  )
}
