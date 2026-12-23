import { useLayoutEffect, useRef, useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'

import { msg } from '@/i18n'
import { envKeys, useCurrentEnvironment, type Environment } from '@/lib/env'
import { newIdempotencyKey } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import {
  Button,
  Checkbox,
  type Column,
  DataTable,
  DescriptionList,
  FormDrawer,
  Hint,
  LOADED,
  Mono,
  Notice,
  PageLoading,
  SectionTitle,
  useExecConfirm,
} from '@/kit'
import type { SaltFileRule } from '../api'
import { InvalidReport } from '../inspection/requests'
import { denied, reason, type Access } from './access'
import { maxTargets, stamp, type Choice, type Job } from './jobs'
import { choices, dispatch, intent, type Intent } from './requests'
import M from './messages.json'

const F = msg.assets.nodes.salt.files
const B = msg.assets.nodes.salt.bindings
export function FileFacts({
  file,
  digest,
}: {
  file: Pick<SaltFileRule, 'source' | 'destination'>
  digest: string
}) {
  return (
    <DescriptionList
      columns={2}
      items={[
        { label: F.source, value: <Mono>{file.source}</Mono> },
        { label: F.destination, value: <Mono>{file.destination}</Mono> },
        { label: F.sha256, value: <Mono>{digest}</Mono>, span: 2 },
      ]}
    />
  )
}

export function DispatchDrawer({
  access,
  seed,
  onClose,
  accepted,
}: {
  access: Access
  seed: SaltFileRule
  onClose: () => void
  accepted: (job: Job) => void
}) {
  const { env, current, canInspect } = access
  const client = useQueryClient()
  const { env: environment } = useCurrentEnvironment()
  const confirm = useExecConfirm()
  const lock = useRef(false)
  const request = useRef<AbortController | null>(null)
  const [selected, select] = useState<Set<string>>(new Set())
  const [backup, setBackup] = useState(true)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string>()
  const [retry, setRetry] = useState<Intent>()
  const [blocked, block] = useState(false)
  useLayoutEffect(
    () => () => {
      request.current?.abort()
    },
    [],
  )
  const scope = useQuery({
    queryKey: [env, 'assets', 'dispatch', access.actor, seed, canInspect],
    queryFn: ({ signal }) => choices({ env, current, signal }, seed, canInspect),
    gcTime: 0,
    staleTime: 0,
    retry: false,
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
  })
  const rows = scope.data?.rows ?? []
  const targets = rows.filter((r) => selected.has(r.assetId))
  const locked = !!retry || busy
  const columns: Column<Choice>[] = [
    {
      key: 'choose',
      title: M.select,
      width: 120,
      render: (_, row) => (
        <Checkbox
          aria-label={[M.select, row.assetId, row.hostName].join(' ')}
          disabled={locked || (!selected.has(row.assetId) && selected.size >= maxTargets)}
          checked={selected.has(row.assetId)}
          onChange={(on) => {
            const next = new Set(selected)
            if (on) next.add(row.assetId)
            else next.delete(row.assetId)
            select(next)
            setError(undefined)
          }}
        >
          {row.hostName}
        </Checkbox>
      ),
    },
    { key: 'ip', title: B.cols.ip, render: (_, row) => <Mono>{row.hostIp}</Mono> },
    { key: 'master', title: M.master, width: 100, render: (_, row) => '#' + row.masterId },
    { key: 'minion', title: B.minion, render: (_, row) => row.minionId },
    { key: 'version', title: F.cols.version, render: (_, row) => <Mono>{row.ruleVersion}</Mono> },
  ]

  async function submit() {
    if (!current() || lock.current || blocked) return
    if (!environment?.name || environment.id !== env) {
      setError(M.noPermission)
      return
    }
    if (!targets.length || targets.length !== selected.size || selected.size > maxTargets) {
      setError(M.countHint)
      return
    }
    lock.current = true
    setBusy(true)
    setError(undefined)
    const controller = new AbortController()
    request.current = controller
    const active = () => current() && !controller.signal.aborted
    const ctx = { env, signal: controller.signal, current: active }
    let sending = false
    const send = async (confirmEnvironment?: string) => {
      if (sending || !active()) return
      sending = true
      const latest = client.getQueryData<Environment[]>(envKeys.list)?.find((e) => e.id === env)
      if (!latest || latest.name !== environment.name || latest.class !== environment.class) {
        block(true)
        setError(M.changed)
        return
      }
      const confirmed = retry ?? intent(newIdempotencyKey(), targets, backup, confirmEnvironment)
      let posted = false
      try {
        if (!retry) {
          const fresh = await choices(ctx, seed, canInspect)
          const chosen = fresh.rows.filter((r) => selected.has(r.assetId))
          if (chosen.length !== targets.length || stamp(chosen, backup) !== confirmed.expected)
            throw new InvalidReport(M.changed)
        }
        if (!active()) return
        posted = true
        const job = await dispatch(ctx, confirmed)
        if (active()) accepted(job)
      } catch (e) {
        if (!active()) return
        if (
          denied(e) ||
          e instanceof InvalidReport ||
          (isApiError(e) && [404, 409].includes(e.status))
        ) {
          block(true)
          setRetry(undefined)
          setError(denied(e) ? M.noPermission : e instanceof InvalidReport ? M.changed : reason(e))
        } else if (posted && (!isApiError(e) || !e.status || e.status >= 500 || e.status < 400)) {
          // 不知道是否已经入队。锁住原选择和幂等键，只有用户操作才重取。
          setRetry(confirmed)
          setError(M.uncertain)
        } else {
          setError(reason(e))
        }
      }
    }
    try {
      if (retry) await send()
      else
        await confirm({
          title: M.confirm,
          danger: true,
          okText: M.send,
          content: (
            <div className="flex flex-col gap-2">
              <strong>
                {environment.name} · {targets.length} {M.unit} ·{' '}
                {backup ? M.withBackup : M.withoutBackup}
              </strong>
              <Mono>{seed.destination}</Mono>
              {targets.map((t) => (
                <span key={t.assetId}>
                  {t.hostName} · {t.hostIp} · {t.minionId}
                </span>
              ))}
            </div>
          ),
          run: send,
        })
    } finally {
      if (active()) setBusy(false)
      lock.current = false
    }
  }

  const loadFailure =
    scope.error instanceof InvalidReport ? scope.error.message : reason(scope.error)
  return (
    <FormDrawer
      open
      size={960}
      title={M.dispatchTitle}
      readOnly={blocked || !rows.length || !!scope.error}
      onSubmit={() => void submit()}
      submitText={retry ? M.retry : M.dispatch}
      submitting={busy}
      onClose={() => {
        if (!lock.current) onClose()
      }}
      error={error}
      extraFooter={
        !blocked &&
        !scope.error && (
          <Hint>
            {M.selected} {selected.size} / {maxTargets} {M.unit}
          </Hint>
        )
      }
    >
      {blocked ? (
        <Notice type="warning">{M.rotate}</Notice>
      ) : scope.error ? (
        <Notice
          type="error"
          action={
            <Button
              variant="outline"
              onClick={() => {
                select(new Set())
                void scope.refetch()
              }}
            >
              {msg.common.retry}
            </Button>
          }
        >
          {loadFailure}
        </Notice>
      ) : scope.isFetching ? (
        <PageLoading />
      ) : (
        <div className="flex flex-col gap-4">
          <FileFacts file={seed} digest={seed.sha256} />
          <Checkbox checked={backup} disabled={locked} onChange={(next) => setBackup(next)}>
            {M.backup}
          </Checkbox>
          {backup ? <Hint>{M.backupHelp}</Hint> : <Notice type="warning">{M.overwrite}</Notice>}
          <SectionTitle>{M.select}</SectionTitle>
          <Hint>{M.selectHelp}</Hint>
          {scope.data?.limited && <Notice type="warning">{M.limited}</Notice>}
          <DataTable
            variant="inset"
            ariaLabel={M.select}
            rowKey={(r) => r.assetId}
            columns={columns}
            data={rows}
            query={LOADED}
            noFoot
            empty={{ title: M.none }}
          />
        </div>
      )}
    </FormDrawer>
  )
}
