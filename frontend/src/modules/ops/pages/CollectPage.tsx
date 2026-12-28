// 文件收集以当前环境和本人会话为边界，每台节点用节点程序自己的账号读文件。受理后只读执行详情。
import { useEffect, useLayoutEffect, useRef, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { Link, useNavigate } from '@/lib/router'

import { msg } from '@/i18n'
import { HostPicker, TargetHostList } from '@/domain/HostPicker/HostPicker'
import type { PickerHost } from '@/domain/HostPicker/hosts'
import { authKeys, useMe, useNavigation, type Me, type Navigation } from '@/lib/auth'
import { envHref, productionConfirmMeta, useCurrentEnvironment, useRequiredEnvId } from '@/lib/env'
import { validRunId } from '@/lib/executions/links'
import { enc, itemsOf } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import { collectOpsFile } from '../api'
import {
  parseTail,
  tailUnits,
  type TailUnit,
  validCollectionPath,
  validHosts,
  validRelativeFile,
} from '../collection'
import {
  collectErrors,
  currentChoice,
  scopeFailure,
  useCollectionChoices,
  type CollectErrors,
  type DirectoryChoice,
} from '../collectionScope'
import T from '../i18n/zh-CN/collect.json'
import s from '../ops.module.css'
import {
  AsideSection,
  Button,
  ConfirmProvider,
  DescriptionList,
  Field,
  FormPage,
  Input,
  Mono,
  Notice,
  Radio,
  RadioGroup,
  Select,
  toast,
  useConfirm,
  useUnsavedGuard,
} from '@/kit'

const C = msg.ops.collect
const directoryLabel = (d?: DirectoryChoice) =>
  d
    ? T.registered.replace('{revision}', String(d.revision)).replace('{name}', () => d.name)
    : T.workspace

const unitLabel = (unit: TailUnit) => (unit === 'B' ? T.tailUnitBytes : unit)

export function CollectPage() {
  const env = useRequiredEnvId()
  const me = useMe()
  const user = me.data?.user
  const nav = useNavigation(env)
  const { env: current, loading } = useCurrentEnvironment()
  if (loading || me.isLoading || nav.isLoading) return <Notice>{msg.common.loading}</Notice>
  if (
    !current?.name?.trim() ||
    !current.class?.trim() ||
    me.error ||
    !user?.id ||
    user.subjectType !== 'user' ||
    nav.error ||
    (nav.data?.environmentId !== undefined && nav.data.environmentId !== env) ||
    !nav.data?.permissions?.includes('ops.collect:execute')
  )
    return <Notice type="error">{T.session}</Notice>
  const prod = productionConfirmMeta({ ...current, class: current.class.trim().toLowerCase() }, env)
  return (
    <ConfirmProvider key={JSON.stringify([user.id, env, prod.confirmEnvironment])}>
      <CollectForm
        env={env}
        actor={user.id}
        prod={prod}
        canRead={nav.data.permissions?.includes('ops.record:read')}
      />
    </ConfirmProvider>
  )
}

function CollectForm({
  env,
  actor,
  prod,
  canRead,
}: {
  env: string
  actor: string
  prod: ReturnType<typeof productionConfirmMeta>
  canRead: boolean
}) {
  const navigate = useNavigate()
  const client = useQueryClient()
  const confirm = useConfirm()
  const [name, setName] = useState('')
  const [hosts, setHosts] = useState<string[]>([])
  const [path, setPath] = useState('')
  const directories = useCollectionChoices(env, actor, canRead)
  const [directory, setDirectory] = useState<DirectoryChoice>()
  const [tail, setTail] = useState(false)
  const [amount, setAmount] = useState('')
  const [unit, setUnit] = useState<TailUnit>('MiB')
  const [errors, setErrors] = useState<CollectErrors>({})
  const pathInput = useRef<HTMLInputElement>(null)
  const tailInput = useRef<HTMLInputElement>(null)
  const directoryInput = useRef<React.ComponentRef<typeof Select>>(null)
  const focusIssue = useRef<keyof CollectErrors | null>(null)
  const [busy, setBusy] = useState(false)
  const [unknown, setUnknown] = useState(false)
  const [accepted, setAccepted] = useState('')
  const active = useRef<AbortController | null>(null)
  const locked = useRef(false)
  useLayoutEffect(() => {
    const op = new AbortController()
    active.current = op
    return () => op.abort()
  }, [canRead, hosts, path, name, directory, tail, amount, unit])

  useUnsavedGuard(
    !accepted && !unknown && !!(name || path || hosts.length || directory || tail),
    () => active.current?.abort(),
  )
  useEffect(() => {
    if (accepted)
      navigate(envHref(env, `ops/runs/${enc(accepted)}`), { state: { collection: accepted } })
  }, [accepted, env, navigate])

  const available = canRead && directories.isSuccess
  const choices = available ? directories.data : []
  const stale = directory && available && !currentChoice(choices, directory)
  const directoryError = errors.directory || (stale ? T.revoked : undefined)
  const scoped = !!directory || tail
  const tailBytes = tail ? parseTail(amount, unit) : undefined
  const rangeLabel = !tail
    ? T.full
    : tailBytes
      ? T.tailSummary.replace('{size}', `${amount} ${unitLabel(unit)}`)
      : T.tail
  const pathLabel = directory ? T.relative : C.path
  const clear = (field: keyof CollectErrors) =>
    setErrors((old) => ({ ...old, [field]: undefined, form: undefined }))
  const disabled = busy || unknown || !!accepted
  const denied = isApiError(directories.error) && [401, 403].includes(directories.error.status)
  const blocked =
    !canRead ||
    denied ||
    disabled ||
    !!directoryError ||
    (scoped && (!available || directories.isFetching))
  // Move focus once per rejected submission, never while the user corrects another field.
  const report = (issues: CollectErrors) => {
    focusIssue.current = issues.directory
      ? 'directory'
      : issues.path
        ? 'path'
        : issues.tailBytes
          ? 'tailBytes'
          : null
    setErrors(issues)
  }
  useEffect(() => {
    if (busy) return
    if (focusIssue.current === 'directory') directoryInput.current?.focus()
    if (focusIssue.current === 'path') pathInput.current?.focus()
    if (focusIssue.current === 'tailBytes') tailInput.current?.focus()
    focusIssue.current = null
  }, [errors, busy])

  // A navigation or sign-out can update the cache before the form unmounts.
  const stillAuthorized = () => {
    const me = client.getQueryState<Me>(authKeys.me)
    const nav = client.getQueryState<Navigation>(authKeys.navigation(env))
    return (
      !me?.error &&
      me?.data?.user?.id === actor &&
      me.data.user.subjectType === 'user' &&
      !nav?.error &&
      (nav?.data?.environmentId === undefined || nav.data.environmentId === env) &&
      nav?.data?.permissions?.includes('ops.collect:execute') &&
      nav.data.permissions?.includes('ops.record:read')
    )
  }
  const handleSubmit = async () => {
    const signal = active.current?.signal
    if (locked.current || blocked || !signal || signal.aborted) return
    const fields: CollectErrors = {}
    // HostPicker 只要求有通道。提交前排除当前快照中的离线项，服务端再核节点和能力。
    const snapshot = client.getQueryData<{ items: PickerHost[] }>([env, 'assets', 'hosts'])
    const online = new Set(
      itemsOf(snapshot)
        .filter(
          (h) =>
            h.goNodeOnline &&
            h.lifecycleStatus !== 'retired' &&
            (h.goNodeId || h.channelType === 'agent'),
        )
        .map((h) => h.hostName),
    )
    if (!validHosts(hosts) || hosts.some((h) => !online.has(h))) fields.hosts = T.hostError
    if (directory ? !validRelativeFile(path) : !validCollectionPath(path))
      fields.path = directory ? T.relativeError : T.pathError
    if (tail && tailBytes === undefined) fields.tailBytes = T.tailError
    report(fields)
    if (Object.keys(fields).length || !stillAuthorized()) return

    locked.current = true
    let sent = false
    try {
      if (
        prod.isProd &&
        !(await confirm({
          ...prod.confirmProps,
          title: C.prodConfirmTitle(path),
          okText: C.submit,
          content: (
            <div className="flex flex-col gap-2">
              <span>{T.confirm.replace('{count}', String(hosts.length))}</span>
              <span>
                {directoryLabel(directory)} · {rangeLabel}
              </span>
            </div>
          ),
        }))
      )
        return
      signal.throwIfAborted()
      setBusy(true)
      // Recheck support even for workspace tails. Old servers may ignore unknown fields.
      if (scoped) {
        const latest = await directories.refetch()
        signal.throwIfAborted()
        if (!latest.isSuccess) {
          focusIssue.current = 'directory'
          setErrors({})
          return
        }
        if (directory && !currentChoice(latest.data, directory))
          return report({ directory: T.revoked })
      }
      if (!stillAuthorized()) return
      const request = {
        name: name.trim() || undefined,
        hosts,
        path,
        confirmEnvironment: prod.confirmEnvironment,
        ...(directory && { directoryId: directory.id, directoryRevision: directory.revision }),
        ...(tail && { tailBytes }),
      }
      sent = true
      const run = await collectOpsFile(env, request, signal)
      if (signal.aborted || !stillAuthorized()) return
      if (
        run?.envId !== env ||
        run.kind !== 'ops_job' ||
        typeof run.id !== 'string' ||
        !validRunId(run.id)
      ) {
        setUnknown(true)
        return
      }
      void toast.info(C.submitted)
      setAccepted(run.id)
    } catch (err) {
      if (signal.aborted) return
      if (!sent) {
        setErrors({ form: T.rejected })
      } else if (!isApiError(err) || !err.status || err.status >= 500 || err.status === 408) {
        setUnknown(true)
      } else {
        report(collectErrors(err, !!directory, tail))
      }
    } finally {
      locked.current = false
      setBusy(false)
    }
  }

  return (
    <FormPage
      error={unknown ? T.unknown : errors.form}
      errorAction={unknown && <Link to={envHref(env, 'ops/runs')}>{T.review}</Link>}
      actions={
        <>
          <Button
            variant="outline"
            disabled={busy}
            onClick={() => navigate(envHref(env, 'ops/runs'))}
          >
            {msg.common.cancel}
          </Button>
          <Button
            aria-label={C.submit}
            aria-busy={busy}
            disabled={blocked}
            loading={busy}
            onClick={() => void handleSubmit()}
          >
            {C.submit}
          </Button>
        </>
      }
      aside={
        <>
          <AsideSection title={C.asideRun}>
            <DescriptionList
              columns={1}
              items={[
                { label: T.reader, value: T.readerValue },
                { label: T.directory, value: directoryLabel(directory) },
                { label: pathLabel, value: path ? <Mono>{path}</Mono> : C.asideNoPath },
                { label: T.range, value: rangeLabel },
                { label: C.result, value: T.result },
              ]}
            />
            <span className="text-13 text-muted-foreground">{T.intro}</span>
          </AsideSection>
          <AsideSection title={C.hosts}>
            <TargetHostList env={env} value={hosts} valueKey="hostName" />
          </AsideSection>
        </>
      }
    >
      <Field label={C.name} error={errors.name}>
        <Input
          aria-label={C.name}
          disabled={disabled}
          value={name}
          aria-invalid={!!errors.name}
          onChange={(e) => {
            setName(e.target.value)
            clear('name')
          }}
        />
      </Field>
      <Field required label={C.hosts} error={errors.hosts}>
        <HostPicker
          env={env}
          value={hosts}
          disabled={disabled}
          status={errors.hosts ? 'error' : undefined}
          onChange={(v) => {
            setHosts(v)
            clear('hosts')
          }}
          valueKey="hostName"
          requireAgent
        />
      </Field>
      <Field required label={T.directory} error={directoryError}>
        <Select
          ref={directoryInput}
          aria-label={T.directory}
          aria-invalid={!!directoryError}
          disabled={!canRead || disabled || directories.isFetching}
          loading={directories.isFetching}
          value={stale || errors.directory ? 'invalid' : (directory?.id ?? 'workspace')}
          renderValue={() => directoryLabel(directory)}
          options={[
            { value: 'workspace', label: T.workspace },
            ...choices.map((d) => ({ value: d.id, label: directoryLabel(d) })),
          ]}
          onSelect={(id) => {
            const next = choices.find((d) => d.id === id)
            if (!next && id !== 'workspace') return
            if (directory?.id !== next?.id) setPath('')
            setDirectory(next)
            setErrors((old) => ({ ...old, directory: undefined, path: undefined, form: undefined }))
          }}
        />
        {canRead && (
          <span className="text-13 text-muted-foreground" role="status">
            {directories.isError
              ? scopeFailure(directories.error)
              : available && !choices.length
                ? T.empty
                : null}
            <Button
              variant="link"
              className={s.inlineLink}
              disabled={disabled || directories.isFetching}
              onClick={() => {
                clear('form')
                void directories.refetch()
              }}
            >
              {T.refresh}
            </Button>
          </span>
        )}
      </Field>
      <Field
        required
        label={pathLabel}
        error={errors.path}
        help={directory ? T.relativeHelp : T.pathHelp}
      >
        <Input
          ref={pathInput}
          aria-label={pathLabel}
          aria-invalid={!!errors.path}
          disabled={disabled}
          value={path}
          onChange={(e) => {
            setPath(e.target.value)
            clear('path')
          }}
          placeholder={directory ? 'app/error.log' : '/opt/hiops/files/app/error.log'}
        />
      </Field>
      <div className="grid grid-cols-12 gap-x-6 gap-y-5">
        <div className="col-span-12 min-w-0 lg:col-span-6">
          <Field required label={T.range} help={directory && !tail ? T.fullHelp : undefined}>
            <RadioGroup
              aria-label={T.range}
              value={tail}
              disabled={!canRead || disabled}
              onChange={(next) => {
                setTail(next)
                clear('tailBytes')
              }}
            >
              <Radio value={false}>{T.full}</Radio>
              <Radio value={true} disabled={!available || directories.isFetching}>
                {T.tail}
              </Radio>
            </RadioGroup>
          </Field>
        </div>
        <div className="col-span-12 min-w-0 lg:col-span-6">
          {tail && (
            <Field required label={T.tailLabel} error={errors.tailBytes} help={T.tailHelp}>
              <div className="flex items-start gap-2">
                <Input
                  ref={tailInput}
                  aria-label={T.tailLabel}
                  aria-invalid={!!errors.tailBytes}
                  wrapperClassName="flex-1"
                  inputMode="numeric"
                  disabled={disabled}
                  value={amount}
                  onChange={(e) => {
                    setAmount(e.target.value)
                    clear('tailBytes')
                  }}
                />
                <Select
                  className="w-24"
                  aria-label={T.tailUnit}
                  disabled={disabled}
                  value={unit}
                  options={(Object.keys(tailUnits) as TailUnit[]).map((value) => ({
                    value,
                    label: unitLabel(value),
                  }))}
                  onChange={(next) => {
                    setUnit(next)
                    clear('tailBytes')
                  }}
                />
              </div>
            </Field>
          )}
        </div>
      </div>
    </FormPage>
  )
}
