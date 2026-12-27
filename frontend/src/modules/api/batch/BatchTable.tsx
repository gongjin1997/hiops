import { useLayoutEffect, useRef, useState, type ComponentProps } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'

import { productionConfirmMeta, useCurrentEnvironment } from '@/lib/env'
import { isApiError } from '@/lib/request/errors'
import { msg } from '@/i18n'
import { boundCaller } from '../caller'
import { gatewayKeys, type GatewayRule } from '../api'
import { applications, current, listKey, readRules, submit, verify, type Session } from './session'
import {
  confirmed,
  item,
  matching,
  mergePage,
  payload,
  save,
  type Action,
  type Item,
} from './model'
import L from './messages.json'
import s from '../api.module.css'
import {
  Checkbox,
  ConfirmProvider,
  DataTable,
  Form,
  FormDrawer,
  useDraftChanges,
  Notice,
  Select,
  useConfirm,
} from '@/kit'

type Props = ComponentProps<typeof DataTable<GatewayRule>> & {
  access: Session
  matches: GatewayRule[]
  selectionKey: string
  revoke: () => void
}
type Result = { type: 'warning' | 'error' | 'success'; text: string }

export function BatchTable(props: Props) {
  return (
    <ConfirmProvider>
      <Selection {...props} />
    </ConfirmProvider>
  )
}

function Selection({ access, matches, revoke, selectionKey, ...table }: Props) {
  const client = useQueryClient()
  const { env } = useCurrentEnvironment()
  const confirm = useConfirm()
  const [picked, pick] = useState<Item[]>([])
  const [grant, setGrant] = useState(false)
  const [busy, setBusy] = useState(false)
  const [result, setResult] = useState<Result>()
  const source = useRef(false)
  const locked = useRef(false)
  const active = useRef<AbortController | null>(null)
  const request = table.query
  const selected = new Map(picked.map((row) => [row.id, row.revision]))
  const rows = matches.filter((row) => selected.get(row.id) === row.revision)
  const [scope, setScope] = useState({ key: selectionKey, refreshing: request.isFetching })
  // 同一条件允许跨页勾选。刷新撤下旧确认，只有筛选或已选修订改变才清空勾选。
  const reset = scope.key !== selectionKey || rows.length !== picked.length
  if (reset || scope.refreshing !== request.isFetching) {
    setScope({ key: selectionKey, refreshing: request.isFetching })
    if (reset) pick([])
    setGrant(false)
    setBusy(false)
    setResult(undefined)
  }
  useLayoutEffect(() => {
    const lifetime = new AbortController()
    active.current = lifetime
    return () => {
      lifetime.abort()
      active.current = null
      locked.current = false
    }
  }, [scope])
  const page = table.data ?? []
  const full =
    page.length > 0 && page.every((row) => selected.has(row.id)) && picked.length < matches.length
  const over = picked.length > 200
  const disabled = busy || request.isFetching || !!request.error
  const describe = (action: Action) =>
    L.title.replace('{action}', L[action]).replace('{n}', String(picked.length))
  const targets = (
    <ul className={s.targets}>
      {rows.map((row) => (
        <li key={row.id}>
          {row.name} · {row.id} · {L.revision} {row.revision}
        </li>
      ))}
    </ul>
  )

  const choose = (items: Item[]) => {
    if (busy) return
    pick(items)
    setResult(undefined)
  }

  async function perform(action: Action, apps: string[] = []) {
    const signal = active.current?.signal
    if (!signal) return
    const same = () => !signal.aborted && current(client, access)
    if (
      !same() ||
      locked.current ||
      disabled ||
      !picked.length ||
      (action !== 'export' && (!access.write || over))
    )
      return
    locked.current = true
    setBusy(true)
    setResult(undefined)
    let sent = false
    const apply = (latest: Awaited<ReturnType<typeof readRules>>) => {
      client.setQueryData(listKey(access), latest)
      for (const row of picked)
        client.removeQueries({ queryKey: gatewayKeys.rule(access.env, row.id), type: 'inactive' })
      pick([])
      setGrant(false)
    }
    try {
      await verify(access, signal)
      if (!same()) return
      const before = await readRules(access, signal)
      if (action === 'grant' && (apps.length !== 1 || apps[0] !== boundCaller(access.env, before)))
        throw new Error(L.expired)
      if (!same()) return
      const ready = matching(picked, before.items)
      if (action === 'export') {
        save(ready)
        setResult({ type: 'success', text: L.saved.replace('{n}', String(ready.length)) })
        return
      }
      const body = payload(action, ready, apps)
      sent = true
      const receipt = await submit(access, body, signal)
      if (!same()) return
      const latest = await readRules(access, signal)
      if (!same()) return
      const changed = confirmed(body, receipt, ready, latest.items)
      apply(latest)
      if (changed === undefined) setResult({ type: 'warning', text: L.unknown })
      else
        setResult({
          type: 'success',
          text: (action === 'grant' ? L.granted : L.deleted)
            .replace('{n}', String(ready.length))
            .replace('{m}', String(changed))
            .replace('{k}', String(ready.length - changed)),
        })
    } catch (error) {
      if (!same()) return
      const status = isApiError(error) ? error.status : 0
      if ([401, 403].includes(status) || (error instanceof Error && error.message === L.revoked)) {
        revoke()
        return
      }
      const stale =
        [409, 404].includes(status) || (error instanceof Error && error.message === L.changed)
      const uncertain = sent && !stale && status !== 422
      setGrant(false)
      pick([])
      setResult({
        type: 'warning',
        text: stale
          ? L.changed
          : uncertain
            ? L.unknown
            : status === 422
              ? L.refused
              : error instanceof Error && error.message === L.expired
                ? L.expired
                : L.retry,
      })
      // 中断后只重读，不能假定操作没有发生。
      try {
        const latest = await readRules(access, signal)
        if (same()) apply(latest)
      } catch (failed) {
        if (!same()) return
        if (isApiError(failed) && [401, 403, 404].includes(failed.status)) revoke()
        else void request.refetch()
      }
    } finally {
      if (!signal.aborted) {
        setBusy(false)
        locked.current = false
      }
    }
  }

  const ask = async (action: 'grant' | 'delete', apps: string[] = []) => {
    const signal = active.current?.signal
    if (!env || !signal || !current(client, access) || disabled || over) return
    const deleting = action === 'delete'
    const accepted = await confirm({
      signal,
      title: describe(action),
      content: (
        <>
          {deleting ? msg.api.rules.deleteBody : L.explain}
          {!deleting && <p>{apps.join(', ')}</p>}
          {targets}
        </>
      ),
      okText: deleting ? L.confirmDelete : L.confirm,
      ...productionConfirmMeta(env, access.env).confirmProps,
      ...(deleting ? { typeToConfirm: env.name || env.id, typeKind: 'environment' as const } : {}),
      danger: deleting,
      warning: !deleting,
    })
    if (accepted && !signal.aborted) await perform(action, apps)
  }

  return (
    <div
      className={s.batchTable}
      onClickCapture={(event) => {
        // 本页取消最后一项与操作条清空均回传空数组，区分两者，保留其他页。
        source.current =
          event.target instanceof HTMLInputElement && event.target.type === 'checkbox'
      }}
    >
      {result && <Notice type={result.type}>{result.text}</Notice>}
      {over && <Notice type="warning">{L.limit}</Notice>}
      {busy && <Notice type="info">{L.working}</Notice>}
      <DataTable<GatewayRule>
        {...table}
        selection={{
          selected: picked.map((row) => row.id),
          disabled: () => disabled,
          onChange: (keys) =>
            choose(
              source.current || keys.length
                ? mergePage(picked, page, new Set(keys.map(String)))
                : [],
            ),
          actions: [
            ...(full
              ? [
                  {
                    key: 'all',
                    label: L.all.replace('{n}', String(matches.length)),
                    onClick: () => choose(matches.map(item)),
                    disabled,
                  },
                ]
              : []),
            ...(access.write && access.apps
              ? [
                  {
                    key: 'grant',
                    label: L.grant,
                    onClick: () => setGrant(true),
                    disabled: disabled || over || !env,
                  },
                ]
              : []),
            { key: 'export', label: L.export, onClick: () => void perform('export'), disabled },
            ...(access.write
              ? [
                  {
                    key: 'delete',
                    label: L.delete,
                    onClick: () => void ask('delete'),
                    danger: true,
                    disabled: disabled || over || !env,
                  },
                ]
              : []),
          ],
        }}
      />
      {grant && (
        <Grant
          access={access}
          title={describe('grant')}
          busy={busy}
          close={() => setGrant(false)}
          apply={(values) => void ask('grant', values)}
        >
          {targets}
        </Grant>
      )}
    </div>
  )
}

function Grant({
  access,
  title,
  busy,
  close,
  apply,
  children,
}: {
  access: Session
  title: string
  busy: boolean
  close: () => void
  apply: (values: string[]) => void
  children: React.ReactNode
}) {
  const [form] = Form.useForm<{ apps: string[]; enable: boolean }>()
  const draft = useDraftChanges()
  const options = useQuery({
    queryKey: [access.env, 'batch-apps', access.key],
    gcTime: 0,
    retry: false,
    queryFn: ({ signal }) => applications(access, signal),
  })
  return (
    <FormDrawer
      open
      title={title}
      dirty={draft.dirty}
      size={480}
      submitText={L.confirm}
      submitting={busy}
      onClose={() => {
        if (!busy) close()
      }}
      onSubmit={() => form.submit()}
    >
      <Notice type="warning">{L.explain}</Notice>
      {children}
      {options.error && <Notice type="error">{L.unavailable}</Notice>}
      <Form
        form={form}
        onValuesChange={draft.markDirty}
        disabled={busy}
        onFinish={(v) => apply(v.apps)}
      >
        <Form.Item
          name="apps"
          label={L.select}
          rules={[{ required: true, type: 'array', min: 1, message: L.missing }]}
        >
          <Select
            multiple
            searchable
            placeholder={L.add}
            loading={options.isFetching}
            options={options.data}
            disabled={!options.isSuccess || busy}
          />
        </Form.Item>
        <Form.Item
          name="enable"
          valuePropName="checked"
          rules={[
            { validator: (_, v) => (v ? Promise.resolve() : Promise.reject(new Error(L.ack))) },
          ]}
        >
          <Checkbox>{L.ack}</Checkbox>
        </Form.Item>
      </Form>
    </FormDrawer>
  )
}
