import { useState, type ReactNode } from 'react'

import { useQueryClient } from '@tanstack/react-query'
import type { ImportScriptRegistration, VersionScriptStatus } from '@/api/schema'
import { msg } from '@/i18n'
import { usePermissions } from '@/lib/auth'
import { useAction } from '@/lib/query/action'
import { labelOf, statusOf } from '@/lib/status'
import {
  deliveryKeys,
  registerVersionScripts,
  useVersionScripts,
  versionSyncKeys,
  type ScriptEntry,
} from '../api'
import R from '../registrationMessages.json'
import { RegistrationAccount, registrationError, useRegistrationCheck } from './RegistrationAccount'
import {
  Button,
  type Column,
  CopyText,
  DataTable,
  ErrorState,
  Form,
  FormModal,
  Hint,
  LOADED,
  Mono,
  Notice,
  StatusDot,
  Tag,
} from '@/kit'

const D = msg.delivery.scripts
type Scope = { env: string; versionId: string; projectId?: string }

function RegisterDialog({ env, versionId, projectId, onClose }: Scope & { onClose: () => void }) {
  const client = useQueryClient()
  const [form] = Form.useForm<{ executeUser?: ImportScriptRegistration }>()
  const check = useRegistrationCheck(env, 'executeUser')
  const scripts = deliveryKeys.versionScripts(env, versionId)
  const project = projectId ? [deliveryKeys.project(env, projectId)] : []
  const invalidate = [scripts, ...project, ...versionSyncKeys(env), [env, 'ops', 'scripts']]
  const action = useAction(
    async (value?: ImportScriptRegistration) => {
      const choice = await check(value)
      try {
        return await registerVersionScripts(
          env,
          versionId,
          choice ? { executeUser: choice.executeUser } : {},
        )
      } catch (error) {
        // 另一位操作人可能刚完成登记。拒绝后也要重读本环境，以真实回读为准。
        for (const queryKey of invalidate) void client.invalidateQueries({ queryKey })
        throw error
      }
    },
    {
      invalidate,
      form,
      errorToast: false,
      success: D.registeredAll,
      onSuccess: onClose,
    },
  )

  return (
    <FormModal
      open
      title={R.register}
      submitText={R.register}
      submitting={action.isPending}
      onClose={onClose}
      onSubmit={() => form.submit()}
      error={registrationError(action.error, 'executeUser')}
    >
      <Form
        form={form}
        disabled={action.isPending}
        onValuesChange={() => action.reset()}
        onFinish={(v) => {
          if (!action.isPending) action.mutate(v.executeUser)
        }}
      >
        <RegistrationAccount env={env} field="executeUser" />
      </Form>
    </FormModal>
  )
}

function RegisterButton({ primary, ...props }: Scope & { primary: boolean }) {
  const [open, setOpen] = useState(false)
  return (
    <>
      <Button variant={primary ? 'default' : 'outline'} onClick={() => setOpen(true)}>
        {D.registerAll}
      </Button>
      {open && <RegisterDialog {...props} onClose={() => setOpen(false)} />}
    </>
  )
}

function SyncButton({ env, versionId }: Scope) {
  const client = useQueryClient()
  const invalidate = [deliveryKeys.versionScripts(env, versionId), ...versionSyncKeys(env)]
  const action = useAction(
    async () => {
      try {
        return await registerVersionScripts(env, versionId, { syncOnly: true })
      } catch (error) {
        // A failed sync may still have filled some gaps or encountered a stale registration.
        for (const queryKey of invalidate) void client.invalidateQueries({ queryKey })
        throw error
      }
    },
    { invalidate, success: R.syncComplete },
  )
  return (
    <Button variant="outline" loading={action.isPending} onClick={() => action.mutate()}>
      {R.retrySync}
    </Button>
  )
}

type Row = ScriptEntry & { registration?: VersionScriptStatus }

// 单元格单行（DESIGN.md「表格」）：次要信息用辅助色跟在主信息后面，放不下省略，悬停看全文
function identity(row?: VersionScriptStatus) {
  if (!row || row.status !== 'approved') return msg.common.empty
  if (row.executeUserSource === 'registered' && row.executeUser) {
    return (
      <span title={`${row.executeUser} ${R.registered}`}>
        <Mono>{row.executeUser}</Mono> <Hint>{R.registered}</Hint>
      </span>
    )
  }
  if (row.executeUserSource === 'agent_process' && row.executeUser === '') {
    return (
      <span title={`${R.agent} ${R.unknownRights}`}>
        {R.agent} <Hint>{R.unknownRights}</Hint>
      </span>
    )
  }
  return R.unknown
}

function knownRegistration(row?: VersionScriptStatus) {
  return row?.status === 'approved' || row?.status === 'unregistered'
}

function status(row?: VersionScriptStatus) {
  if (!row || !knownRegistration(row)) return R.statusUnknown
  const repo = row.status === 'approved' ? row.opsScriptName : ''
  const { label, tone } = statusOf('script', row.status)
  return (
    <span title={repo ? `${label}${msg.common.colon}${R.repository} ${repo}` : label}>
      <StatusDot tone={tone}>{label}</StatusDot>
      {row.reusedExisting && (
        <>
          {' '}
          <Tag>{D.reused}</Tag>
        </>
      )}
      {row.changedFromPrev && (
        <>
          {' '}
          <Tag>{D.changed}</Tag>
        </>
      )}
      {repo && (
        <>
          {' '}
          <Hint>{repo}</Hint>
        </>
      )}
    </span>
  )
}

const columns: Column<Row>[] = [
  {
    key: 'name',
    title: D.cols.name,
    width: 136,
    render: (_, row) => (
      <span title={row.path ? `${row.name} ${row.path}` : row.name}>
        {row.name}
        {row.path && (
          <>
            {' '}
            <Hint>{row.path}</Hint>
          </>
        )}
      </span>
    ),
  },
  { key: 'svc', title: D.cols.service, width: 96, dataIndex: 'service' },
  {
    key: 'type',
    title: D.cols.type,
    width: 72,
    render: (_, row) => labelOf(D.type, row.type, 'delivery.scriptType'),
  },
  {
    key: 'sha',
    title: D.cols.digest,
    width: 116,
    render: (_, row) => <CopyText value={row.sha256} head={5} tail={3} />,
  },
  { key: 'st', title: D.cols.status, width: 120, render: (_, row) => status(row.registration) },
  { key: 'account', title: R.account, width: 144, render: (_, row) => identity(row.registration) },
]

export function VersionScripts({
  env,
  versionId,
  projectId,
  manifest,
  canRegister = true,
  artifacts,
  primary = true,
}: Scope & {
  manifest?: ScriptEntry[]
  canRegister?: boolean
  artifacts?: ReactNode
  /** 登记按钮用主按钮；所在视图已经有主按钮时传 false */
  primary?: boolean
}) {
  const perms = usePermissions(env)
  const canRead = !perms.error && perms.has('ops.record:read')
  const scripts = useVersionScripts(env, versionId, canRead)
  if (!canRead && !manifest) return <Notice type="info">{R.noRead}</Notice>
  if (canRead && scripts.error)
    return <ErrorState error={scripts.error} onRetry={() => void scripts.refetch()} />

  const view =
    canRead && !scripts.isPlaceholderData && (scripts.isFetchedAfterMount || !scripts.isFetching)
      ? scripts.data
      : undefined
  const byName = new Map(view?.items.map((r) => [r.scriptName, r]))
  const rows = manifest
    ? manifest.map((script) => {
        const item = byName.get(script.name)
        return {
          ...script,
          registration:
            item &&
            item.service === script.service &&
            item.type === script.type &&
            item.sha256 === script.sha256
              ? item
              : undefined,
        }
      })
    : view?.items.map((registration) => ({
        ...registration,
        name: registration.scriptName,
        path: '',
        registration,
      }))
  const writable = canRegister && canRead && perms.has('ops.script:write')
  const matches =
    view?.items.length === rows?.length && rows?.every((row) => knownRegistration(row.registration))
  const pending =
    view?.allApproved === false &&
    matches &&
    rows?.some((row) => row.registration?.status === 'unregistered')
  const canSync =
    writable &&
    !projectId &&
    !!manifest &&
    view?.allApproved === true &&
    matches &&
    rows?.every((row) => row.registration?.status === 'approved')
  const noScripts = !!view && !view.items.length && !rows?.length
  return (
    <div className="flex flex-col gap-4">
      {(!noScripts || canSync) && (
        <Notice type="info">
          {!noScripts && (canRead ? R.intro : R.noRead)}
          {pending && artifacts && R.artifactHelp}
          {canSync && R.retryHelp}
        </Notice>
      )}
      {view && (artifacts || (writable && pending) || canSync) && (
        <div className="flex flex-wrap items-center justify-end gap-2">
          {artifacts}
          {canSync && (
            <SyncButton key={JSON.stringify([env, versionId])} env={env} versionId={versionId} />
          )}
          {writable && pending && (
            <RegisterButton
              key={JSON.stringify([env, versionId, projectId])}
              env={env}
              versionId={versionId}
              projectId={projectId}
              primary={primary}
            />
          )}
        </div>
      )}
      <DataTable<Row>
        variant="inset"
        columns={columns}
        data={canRead && !view ? undefined : rows}
        rowKey={(r) => `${r.service}:${r.name}`}
        query={canRead ? scripts : LOADED}
        empty={{ title: noScripts ? R.noScripts : msg.common.empty }}
      />
    </div>
  )
}
