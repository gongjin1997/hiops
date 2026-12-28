import { useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'

import { Plus } from 'lucide-react'
import { msg } from '@/i18n'
import { authKeys, useMe, useNavigation } from '@/lib/auth'
import { useEnvironments } from '@/lib/env'
import { newIdempotencyKey } from '@/lib/request/client'
import { bindingKey, fileStores, problem, registryKey, type Store } from './api'
import { StoreEditor } from './StoreEditor'
import { useOperation } from './useOperation'
import L from './messages.json'
import {
  Button,
  type Column,
  ConfirmProvider,
  DataTable,
  Hint,
  LOADED,
  Loading,
  NameLink,
  Notice,
  RefreshButton,
  RowActions,
  SectionTitle,
  StatusDot,
  toast,
  useConfirm,
} from '@/kit'

const C = msg.admin.common
type Panel = { row?: Store; view: boolean }
type Attempt = { revision: number; passed?: boolean }

export function ObjectStores() {
  const nav = useNavigation(undefined)
  const me = useMe()
  const actor = me.data?.user.id
  const perms = nav.data?.platformPermissions ?? nav.data?.permissions ?? []
  if (nav.isLoading || me.isLoading) return <Loading />
  if (nav.error || me.error || !actor || !perms.includes('system.integration:read')) {
    return <Notice type="error">{L.denied}</Notice>
  }
  const write = perms.includes('system.integration:write')
  return (
    <ConfirmProvider key={JSON.stringify([actor, write])}>
      <Registry actor={actor} write={write} />
    </ConfirmProvider>
  )
}

function Registry({ actor, write }: { actor: string; write: boolean }) {
  const client = useQueryClient()
  const confirm = useConfirm()
  const envs = useEnvironments()
  const query = useQuery({
    queryKey: [...registryKey(actor), write],
    queryFn: ({ signal }) => fileStores.list(signal),
    gcTime: 0,
    staleTime: 0,
    retry: false,
  })
  const [panel, setPanel] = useState<Panel>()
  const [attempts, setAttempts] = useState(new Map<string, Attempt>())
  const [error, setError] = useState('')
  const operation = useOperation()
  const blocked = query.isFetching || operation.busy
  const denied = error === L.denied || problem(query.error, '') === L.denied
  const rows = denied || query.error ? undefined : query.data
  const options = envs.error
    ? []
    : (envs.data ?? []).map((env) => ({ value: env.id, label: env.name + ' · ' + env.id }))
  const envLabel = (id: string) => options.find((opt) => opt.value === id)?.label ?? id

  async function refresh() {
    if (denied) await client.invalidateQueries({ queryKey: authKeys.navigation('') })
    if (envs.error || !options.length) void envs.refetch()
    setAttempts(new Map())
    await query.refetch()
    setError('')
  }

  function reload(issue: string) {
    setError(issue)
    setAttempts(new Map())
    if (issue === L.denied) {
      setPanel(undefined)
      void client.invalidateQueries({ queryKey: authKeys.navigation('') })
    } else {
      void query.refetch()
    }
  }

  function changed(row: Store, text: string) {
    setPanel(undefined)
    setError('')
    setAttempts((previous) => {
      const next = new Map(previous)
      next.delete(row.id)
      return next
    })
    void toast.success(text)
    void query.refetch()
    void client.invalidateQueries({ queryKey: bindingKey(row.envId) })
  }

  function test(row: Store) {
    if (!write || blocked) return
    setError('')
    const record = (passed?: boolean) =>
      setAttempts((previous) => new Map(previous).set(row.id, { revision: row.revision, passed }))
    record()
    void operation.run(
      (signal) => fileStores.test(row, signal),
      record,
      (error) => reload(problem(error, L.unknownTest)),
    )
  }

  async function remove(row: Store) {
    if (!write || blocked) return
    const ok = await confirm({
      title: (
        <span className="[overflow-wrap:anywhere]">
          {L.remove} · {row.name}
        </span>
      ),
      danger: true,
      okText: L.confirmRemove,
      content: (
        <div className="flex flex-col gap-2">
          <strong>
            {envLabel(row.envId)} · {L.revision} {row.revision}
          </strong>
          <span>
            {L.removeHint}
            {L.protected}
          </span>
        </div>
      ),
    })
    if (!ok) return
    setError('')
    void operation.run(
      (signal) => fileStores.remove(row, newIdempotencyKey(), signal),
      () => changed(row, C.deleted),
      (error) => reload(problem(error, L.unknownDelete)),
    )
  }

  const columns: Column<Store>[] = [
    {
      key: 'name',
      title: L.name,
      width: 128,
      render: (_, row) => (
        <div className="flex items-center gap-1">
          <NameLink
            onClick={() => {
              if (!operation.busy) setPanel({ row, view: true })
            }}
          >
            {row.name}
          </NameLink>
          <Hint>
            {L.revision} {row.revision}
          </Hint>
        </div>
      ),
    },
    { key: 'env', title: L.env, width: 106, render: (_, row) => envLabel(row.envId) },
    {
      key: 'bucket',
      title: msg.admin.env.storage.bucket,
      width: 120,
      render: (_, row) => row.config.bucket,
    },
    {
      key: 'credential',
      title: L.credentials,
      width: 80,
      render: (_, row) => (row.hasCredentials ? C.configured : C.unconfigured),
    },
    {
      key: 'test',
      title: L.test,
      width: 92,
      render: (_, row) => {
        const attempt = attempts.get(row.id)
        if (attempt?.revision !== row.revision) return <Hint>{L.untested}</Hint>
        if (attempt.passed === undefined)
          return <StatusDot tone="processing">{C.testing}</StatusDot>
        return (
          <StatusDot tone={attempt.passed ? 'success' : 'error'}>
            {attempt.passed ? L.passed : L.failed}
          </StatusDot>
        )
      },
    },
  ]
  if (write)
    columns.push({
      key: 'ops',
      title: C.actions,
      width: 156,
      render: (_, row) => (
        <RowActions
          actions={[
            {
              key: 'edit',
              label: C.edit,
              disabled: blocked,
              disabledReason: L.busy,
              onClick: () => setPanel({ row, view: false }),
            },
            {
              key: 'test',
              label: C.test,
              disabled: blocked,
              disabledReason: L.busy,
              onClick: () => test(row),
            },
            {
              key: 'delete',
              label: C.delete,
              disabled: blocked,
              disabledReason: L.busy,
              danger: true,
              onClick: () => void remove(row),
            },
          ]}
        />
      ),
    })

  const issue = query.error ? problem(query.error, L.readError) : error
  return (
    <div className="flex flex-col gap-3">
      <SectionTitle
        topic="storage"
        extra={
          <div className="flex flex-wrap items-center gap-2">
            {issue ? (
              <Button
                variant="outline"
                loading={query.isFetching}
                disabled={operation.busy}
                onClick={() => void refresh()}
              >
                {L.reread}
              </Button>
            ) : (
              <RefreshButton
                onRefresh={() => void refresh()}
                refreshing={query.isFetching}
                disabled={operation.busy}
              />
            )}
            {write && rows && !!options.length && (
              <Button
                variant="outline"
                disabled={blocked}
                onClick={() => setPanel({ view: false })}
              >
                <Plus aria-hidden />
                {L.add}
              </Button>
            )}
          </div>
        }
      >
        {L.registry}
      </SectionTitle>
      <Hint>
        {L.intro} <span>{L.protected}</span>
      </Hint>
      {write && !envs.isLoading && !options.length && (
        <Notice type="warning">{envs.error ? L.envError : L.envEmpty}</Notice>
      )}
      {issue && <Notice type="error">{issue}</Notice>}
      {query.isLoading && <Loading rows={2} />}
      {rows && (
        <DataTable
          ariaLabel={L.registry}
          variant="inset"
          noFoot
          columns={columns}
          data={rows}
          query={LOADED}
          rowKey={(row) => row.id}
          empty={{ title: L.empty }}
        />
      )}
      {attempts.size > 0 && <Hint>{L.probeHint}</Hint>}
      {rows && panel && (
        <StoreEditor
          {...panel}
          options={options}
          close={() => setPanel(undefined)}
          stale={
            !!panel.row &&
            !rows.some((row) => row.id === panel.row?.id && row.revision === panel.row.revision)
          }
          saved={(row) => changed(row, C.saved)}
          reload={reload}
        />
      )}
    </div>
  )
}
