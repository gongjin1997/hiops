import { useEffect, useRef, useState } from 'react'
import { useQuery } from '@tanstack/react-query'

import type { NotificationBinding as Binding, NotificationOptions } from '@/api/schema'
import { msg } from '@/i18n'
import { envApi } from '@/lib/env'
import { api, enc, newIdempotencyKey } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import N from './messages.json'
import {
  Button,
  CheckboxGroup,
  ConfirmProvider,
  CopyText,
  DescriptionList,
  Form,
  FormModal,
  Hint,
  Loading,
  Notice,
  Select,
  useConfirm,
  useUnsavedGuard,
} from '@/kit'

/** 按用途分两种：定时任务的执行结果、服务检查的告警 */
const PURPOSES = {
  task: {
    collection: 'schedules',
    events: [
      { value: 'succeeded', label: N.task.succeeded },
      { value: 'failed', label: N.task.failed },
    ],
    words: N.task,
  },
  alert: {
    collection: 'checks',
    events: [
      { value: 'triggered', label: N.alert.triggered },
      { value: 'recovered', label: N.alert.recovered },
    ],
    words: N.alert,
  },
}
type Purpose = keyof typeof PURPOSES
type Row = { id: string; name: string }

const C = msg.common
const channelTypes = new Map([
  ['webhook', 'Webhook'],
  ['wecom', 'WeCom'],
  ['dingtalk', 'DingTalk'],
  ['feishu', 'Feishu'],
  ['smtp', 'SMTP'],
])

const sameSelection = (a: Binding, b: Binding) =>
  a.channelIds.length === b.channelIds.length &&
  a.channelIds.every((id) => b.channelIds.includes(id)) &&
  a.events.length === b.events.length &&
  a.events.every((event) => b.events.includes(event))

const status = (e: unknown) => (isApiError(e) ? e.status : undefined)

async function channels(env: string, purpose: Purpose, signal: AbortSignal) {
  const response = await api.get<NotificationOptions>(envApi(env, '/notification-options'), {
    query: { purpose },
    signal,
  })
  if (!Array.isArray(response?.items)) throw new Error(N.readError)
  return response.items
    .filter(
      (c) =>
        channelTypes.has(c?.kind) &&
        c.enabled === true &&
        c.available === true &&
        typeof c.id === 'string' &&
        c.id.trim() &&
        typeof c.name === 'string' &&
        c.name.trim() &&
        !/:\/\//.test(c.name),
    )
    .map(({ id, name, kind, testStatus }) => ({
      value: id,
      label: name,
      channelType: channelTypes.get(kind),
      status: N.tests[testStatus] ?? N.tests.unknown,
    }))
}

function binding(value: Binding, events: { value: string }[]) {
  if (
    !Number.isSafeInteger(value?.revision) ||
    value.revision < 0 ||
    !Array.isArray(value.channelIds) ||
    !value.channelIds.every((id) => typeof id === 'string' && id) ||
    !Array.isArray(value.events) ||
    !value.events.every((event) => events.some((e) => e.value === event)) ||
    !!value.events.length !== !!value.channelIds.length
  )
    throw new Error(N.unconfirmed)
  return { revision: value.revision, channelIds: value.channelIds, events: value.events }
}

function problem(error: unknown, retry?: () => void, text = N.readError) {
  const code = status(error)
  const id = isApiError(error) ? (error.details.requestId ?? error.body.requestId) : undefined
  const reason = code === 403 ? N.denied : code === 404 ? N.missing : text
  return (
    <Notice
      type="error"
      action={
        retry &&
        code !== 403 &&
        code !== 404 && (
          <Button variant="outline" size="sm" onClick={retry}>
            {C.retry}
          </Button>
        )
      }
    >
      {reason}
      {typeof id === 'string' && /^[\w-]{1,80}$/.test(id) && (
        <>
          {' '}
          {N.number} <CopyText value={id} />
        </>
      )}
    </Notice>
  )
}

// 列表按用途决定是否显示入口。弹窗再次订阅并复核候选，独立等待候选和绑定两个请求。
function useChannels(env: string, purpose: Purpose, enabled = true) {
  return useQuery({
    queryKey: [env, 'notification-options', purpose],
    queryFn: ({ signal }) => channels(env, purpose, signal),
    enabled,
    gcTime: 0,
    retry: false,
    refetchOnMount: 'always',
  })
}

export function useNotificationBinding<T extends Row>(
  env: string,
  purpose: Purpose,
  enabled: boolean,
  rows: T[] | undefined,
  canEdit: (row: T) => boolean,
) {
  const [id, select] = useState<string>()
  const row = rows?.find((item) => item.id === id)
  const editable = !!row && canEdit(row)
  const options = useChannels(env, purpose, enabled)
  const refresh = () => {
    if (enabled) void options.refetch()
  }
  const available =
    enabled && options.isSuccess && options.isFetchedAfterMount && !!options.data?.length
  return {
    refresh,
    available,
    action: (target: string) =>
      available && {
        key: 'notify',
        label: N.title,
        onClick: () => select(target),
      },
    feedback:
      enabled &&
      !row &&
      (options.isLoading ? (
        <span role="status">{N.loading}</span>
      ) : (
        options.isError && status(options.error) !== 404 && problem(options.error, refresh)
      )),
    // A pending overwrite confirmation belongs to this object and edit permission only.
    dialog: enabled && row && (
      <ConfirmProvider key={JSON.stringify([env, row.id, editable])}>
        <BindingDialog
          env={env}
          purpose={purpose}
          row={row}
          editable={editable}
          close={() => select(undefined)}
        />
      </ConfirmProvider>
    ),
  }
}

function BindingDialog({
  env,
  purpose,
  row,
  editable,
  close,
}: {
  env: string
  purpose: Purpose
  row: Row
  editable: boolean
  close: () => void
}) {
  const { collection, events, words } = PURPOSES[purpose]
  const options = useChannels(env, purpose)
  const path = envApi(env, `/${collection}/${enc(row.id)}/notification-binding`)
  const current = useQuery({
    queryKey: [env, collection, row.id, 'notification-binding'],
    queryFn: async ({ signal }) => binding(await api.get<Binding>(path, { signal }), events),
    retry: false,
    gcTime: 0,
    refetchOnMount: 'always',
  })
  const confirm = useConfirm()
  const [draft, setDraft] = useState<Binding>()
  const [attempted, setAttempted] = useState(false)
  const [failure, setFailure] = useState<unknown>()
  const [saved, setSaved] = useState<Binding>()
  const [pending, setPending] = useState(false)
  const intent = useRef<{ body: string; key: string }>(undefined)
  const lock = useRef<AbortController>(undefined)
  useEffect(() => () => lock.current?.abort(), [])
  const latest = current.data
  const value = draft ?? latest
  const items = options.data ?? []
  const names = new Map(items.map((item) => [item.value, item.label]))
  const missing = value?.channelIds.some((id) => !names.has(id))
  const error = [403, 404].includes(status(failure) ?? 0)
    ? failure
    : (current.error ?? options.error)
  const denied = status(error) === 403 || status(error) === 404
  const loading =
    current.isFetching || options.isFetching || current.isPending || (pending && !!saved)
  const conflict = !!draft && (status(failure) === 409 || draft.revision !== latest?.revision)
  const unlink = !!latest?.channelIds.length && !value?.channelIds.length && !value?.events.length
  const writable = editable && !error && !!items.length && !!latest && !loading && !saved
  const dirty = !!draft && !!latest && !sameSelection(draft, latest) && !saved && !denied
  useUnsavedGuard(dirty)

  const reload = () => {
    void current.refetch()
    void options.refetch()
  }
  const change = (next: Binding) => {
    setDraft(next)
    setFailure(undefined)
    setAttempted(false)
  }

  async function submit() {
    if (!writable || !latest || !value || lock.current) return
    setAttempted(true)
    if (
      !draft ||
      !dirty ||
      (!unlink && (!value.channelIds.length || !value.events.length || missing))
    )
      return
    const controller = new AbortController()
    lock.current = controller
    const { signal } = controller
    try {
      if (
        conflict &&
        !(await confirm({
          title: N.confirm,
          content: (
            <div className="flex flex-col gap-2">
              <b>{row.name}</b>
              {unlink ? N.stop : N.replace}
            </div>
          ),
          warning: true,
          okText: N.overwrite,
        }))
      )
        return
      if (signal.aborted) return
      setPending(true)
      // 只使用本对象的绑定版本。冲突后先展示重读值，明确确认后才允许以该版本覆盖。
      const body = { revision: latest.revision, channelIds: draft.channelIds, events: draft.events }
      const encoded = JSON.stringify(body)
      if (intent.current?.body !== encoded)
        intent.current = { body: encoded, key: newIdempotencyKey() }
      const result = binding(
        await api.put<Binding>(path, body, { idempotencyKey: intent.current.key, signal }),
        events,
      )
      if (signal.aborted) return
      if (result.revision !== body.revision + 1 || !sameSelection(result, body))
        throw new Error(N.unconfirmed)
      setSaved(result)
      setFailure(undefined)
      await current.refetch()
    } catch (e) {
      if (signal.aborted) return
      setFailure(e)
      if (status(e) === 409) reload()
      if (status(e) === 422) void options.refetch()
    } finally {
      lock.current = undefined
      setPending(false)
    }
  }

  const summary = latest && (
    <DescriptionList
      columns={1}
      items={[
        {
          label: N.channels,
          value:
            latest.channelIds.map((id) => names.get(id) ?? N.unavailable).join(N.sep) || N.empty,
        },
        {
          label: N.events,
          value: events
            .filter((e) => latest.events.includes(e.value))
            .map((e) => e.label)
            .join(N.sep),
        },
      ]}
    />
  )
  const rejectedEvent =
    isApiError(failure) && failure.fieldErrors.some((field) => field.field === 'events')
  const channelError =
    missing || (status(failure) === 422 && !rejectedEvent)
      ? N.stale
      : attempted && !unlink && !value?.channelIds.length
        ? N.channelRequired
        : undefined
  const eventError = rejectedEvent
    ? N.invalidEvent
    : attempted && !unlink && !value?.events.length
      ? N.eventRequired
      : undefined

  function content() {
    if (loading) return <Loading rows={3} />
    if (error) return problem(error, reload, saved ? N.refreshError : N.readError)
    if (!items.length) return problem(null, reload, N.noOptions)
    if (!value || !latest) return problem(null, reload)
    if (saved) {
      const verified = saved.revision === latest.revision && sameSelection(saved, latest)
      if (!verified && latest.revision <= saved.revision)
        return problem(null, reload, N.unconfirmed)
      return (
        <div className="flex flex-col gap-4">
          <Notice type={verified ? 'success' : 'warning'}>
            {verified ? (saved.channelIds.length ? N.saved : N.removed) : N.changed}
          </Notice>
          {summary}
        </div>
      )
    }
    if (!editable)
      return (
        <div className="flex flex-col gap-4">
          <Notice>{words.readonly}</Notice>
          {summary}
        </div>
      )
    return (
      <div className="flex flex-col gap-4">
        {conflict && (
          <>
            <Notice type="warning" title={C.errors.conflict}>
              {N.compare}
            </Notice>
            {summary}
          </>
        )}
        <Form disabled={pending}>
          <Form.Item
            label={N.channels}
            required={!unlink}
            help={channelError}
            validateStatus={channelError ? 'error' : undefined}
          >
            <Select
              multiple
              aria-label={N.channels}
              autoFocus
              placeholder={N.choose}
              searchable
              options={items}
              renderOption={(it) => {
                const c = items.find((x) => x.value === it.value)
                return (
                  <>
                    <span>{it.label}</span>{' '}
                    {c && (
                      <Hint>
                        {c.channelType}
                        {C.titleSep}
                        {c.status}
                      </Hint>
                    )}
                  </>
                )
              }}
              renderValue={({ value: id }) => names.get(String(id)) ?? N.unavailable}
              value={value.channelIds}
              onChange={(ids) => change({ ...value, channelIds: ids.map(String) })}
            />
          </Form.Item>
          <Form.Item
            label={N.events}
            required={!unlink}
            help={eventError}
            validateStatus={eventError ? 'error' : undefined}
          >
            <CheckboxGroup
              options={events}
              value={value.events}
              onChange={(next) => change({ ...value, events: next })}
            />
          </Form.Item>
          {unlink ? (
            <Notice type="warning">{N.stop}</Notice>
          ) : (
            <Notice
              action={
                !!latest.channelIds.length && (
                  <Button
                    variant="destructive-outline"
                    size="sm"
                    onClick={() => change({ ...value, channelIds: [], events: [] })}
                  >
                    {N.unlink}
                  </Button>
                )
              }
            >
              {words.hint}
            </Notice>
          )}
        </Form>
        {attempted && !dirty && !channelError && !eventError && <Notice>{N.unchanged}</Notice>}
        {!!failure &&
          status(failure) !== 409 &&
          status(failure) !== 422 &&
          (isApiError(failure)
            ? problem(failure, undefined, N.saveError)
            : problem(failure, reload, N.unconfirmed))}
      </div>
    )
  }

  return (
    <FormModal
      open
      title={N.title + C.titleSep + row.name}
      onClose={() => {
        if (!lock.current) close()
      }}
      onSubmit={() => void submit()}
      submitting={pending}
      dirty={dirty}
      readOnly={!writable}
      danger={unlink}
      submitText={conflict ? N.overwrite : unlink ? N.unlinkConfirm : C.save}
    >
      {content()}
    </FormModal>
  )
}
