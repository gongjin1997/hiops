import { useEffect, useLayoutEffect, useRef, useState, type KeyboardEvent } from 'react'
import { useLocation, useNavigate } from '@/lib/router'
import { useQueryClient } from '@tanstack/react-query'

import { msg } from '@/i18n'
import { authKeys, loginUrl, type Me, type Navigation } from '@/lib/auth'
import { envKeys, type Environment } from '@/lib/env'
import { itemsOf } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import { assetKeys, type AssetModel, type AssetModelInput } from '../api'
import {
  access,
  confirmed,
  fieldError,
  fields,
  initial,
  normalize,
  payload,
  subjectKey,
  unchanged,
  writable,
  writeModel,
  type Field,
  type Operation,
} from './contract'
import { issues, type Issues } from './feedback'
import L from './messages.json'
import { Button, Form, FormModal, Input, Modal, Notice, Textarea, toast } from '@/kit'

const M = msg.assets.models

interface Props {
  env: string
  appId: string
  subject: string
  operation: Operation
  onClose: () => void
}

export function ModelDialog({ env, appId, subject, operation, onClose }: Props) {
  const client = useQueryClient()
  const navigate = useNavigate()
  const location = useLocation()
  const [form] = Form.useForm<AssetModelInput>()
  const [pending, setPending] = useState(false)
  const [dirty, setDirty] = useState(false)
  const [issue, setIssue] = useState<Issues>()
  const [readback, setReadback] = useState<string>()
  const active = useRef(false)
  const lock = useRef(false)
  const notice = useRef<HTMLDivElement>(null)
  const cancel = useRef<HTMLButtonElement>(null)
  const row = operation.kind === 'create' ? undefined : operation.row
  const deleting = operation.kind === 'delete'

  useLayoutEffect(() => {
    active.current = true
    return () => {
      active.current = false
    }
  }, [])
  useEffect(() => {
    if (pending || !issue) return
    const first = issue.fields?.[0]?.name
    if (first && !issue.locked) form.scrollToField(first, { focus: true, block: 'center' })
    else notice.current?.focus()
  }, [issue, form, pending])

  function current() {
    const me = client.getQueryState<Me>(authKeys.me)
    const nav = client.getQueryState<Navigation>(authKeys.navigation(env))
    const target = client.getQueryState<Environment[]>(envKeys.list)
    return (
      active.current &&
      !me?.error &&
      subjectKey(me?.data) === subject &&
      !nav?.error &&
      access(env, nav?.data).write &&
      !target?.error &&
      !!target?.data?.some((entry) => entry.id === env && entry.appId === appId)
    )
  }

  function validTarget() {
    const list = client.getQueryState<{ items: AssetModel[] }>(assetKeys.models(env))
    const items = itemsOf(list?.data)
    if (!list?.data || list.error || list.fetchStatus !== 'idle' || !Array.isArray(items))
      return false
    if (!row) return true
    const matches = items.filter((item) => item?.id === row.id)
    const latest = matches.length === 1 ? normalize(matches[0]) : undefined
    return !!latest && writable(latest, env, appId) && unchanged(row, latest)
  }

  // There is no server idempotency contract for model creation. An ambiguous
  // response may only be followed by a read, never a second automatic write.
  async function refresh() {
    if (!issue?.uncertain || !current() || lock.current) return
    lock.current = true
    setReadback(L.reloading)
    try {
      await client.refetchQueries(
        { queryKey: assetKeys.models(env), exact: true },
        { throwOnError: true },
      )
      if (current()) setReadback(L.reloaded)
    } catch {
      if (current()) setReadback(L.readFailed)
    } finally {
      lock.current = false
    }
  }

  async function submit(values: AssetModelInput) {
    if (lock.current || issue?.locked || !current()) return
    if (!validTarget()) {
      setIssue({ failure: L.changed, locked: true })
      return
    }
    const body = payload(row ? { ...values, code: row.code } : values)
    if (!deleting && new TextEncoder().encode(JSON.stringify(body)).length > 64 * 1024) {
      setIssue({ failure: L.limit })
      return
    }
    lock.current = true
    setPending(true)
    setIssue(undefined)
    try {
      const result = await writeModel(env, operation, body)
      if (!current()) return
      if (!confirmed(result, operation, body, appId)) {
        setIssue(issues(undefined, deleting))
        return
      }
      void client.invalidateQueries({ queryKey: assetKeys.models(env) })
      void toast.success(deleting ? M.removed : M.saved)
      onClose()
    } catch (error) {
      if (!current()) return
      const next = issues(error, deleting)
      if (next.fields) form.setFields(next.fields)
      setIssue(next)
      if (isApiError(error) && error.status === 401) {
        void navigate(loginUrl(location.pathname + location.search), { replace: true })
      }
    } finally {
      lock.current = false
      if (active.current) setPending(false)
    }
  }

  function requestSubmit() {
    if (lock.current || issue?.locked) return
    if (deleting) void submit(initial(row))
    else form.submit()
  }

  function keyDown(event: KeyboardEvent<HTMLFormElement>) {
    if (
      event.key !== 'Enter' ||
      event.nativeEvent.isComposing ||
      !(event.target instanceof HTMLInputElement)
    )
      return
    event.preventDefault()
    requestSubmit()
  }

  const rules = (name: Field) => [
    {
      validator: (_: unknown, raw?: string) => {
        const problem = fieldError(name, raw)
        return problem ? Promise.reject(new Error(problem)) : Promise.resolve()
      },
    },
  ]
  const multiline = (value?: string) => !!value && /[\r\n]/.test(value)
  const close = () => {
    if (!lock.current) onClose()
  }
  const content = (
    <div className="flex flex-col gap-4">
      {issue?.top && (
        <div tabIndex={-1} ref={notice}>
          <Notice type="error">{issue.top}</Notice>
        </div>
      )}
      {deleting ? (
        M.removeBody
      ) : (
        <Form
          form={form}
          initialValues={initial(row)}
          disabled={pending || !!issue?.locked}
          validateTrigger="onBlur"
          scrollToFirstError={{ focus: true, block: 'center' }}
          onKeyDown={keyDown}
          onFinish={submit}
          onValuesChange={(changed) => {
            if (lock.current || issue?.locked) return
            setDirty(true)
            setIssue(undefined)
            form.setFields(
              fields
                .filter((name) => Object.hasOwn(changed, name))
                .map((name) => ({ name, errors: [] })),
            )
          }}
        >
          <Form.Item name="name" label={M.name} required rules={rules('name')}>
            {multiline(row?.name) ? <Textarea rows={2} autoFocus /> : <Input autoFocus />}
          </Form.Item>
          <Form.Item
            name="code"
            label={M.code}
            required
            rules={rules('code')}
            extra={row ? L.codeHint : undefined}
          >
            {multiline(row?.code) ? <Textarea readOnly rows={2} /> : <Input readOnly={!!row} />}
          </Form.Item>
          <Form.Item name="groupName" label={M.group} rules={rules('groupName')}>
            {multiline(row?.groupName) ? <Textarea rows={2} /> : <Input />}
          </Form.Item>
          <Form.Item name="description" label={M.description} rules={rules('description')}>
            <Textarea rows={3} />
          </Form.Item>
        </Form>
      )}
      {issue?.failure && (
        <div tabIndex={-1} ref={notice}>
          <Notice
            type="error"
            action={
              issue.uncertain && (
                <Button
                  variant="outline"
                  size="sm"
                  loading={readback === L.reloading}
                  onClick={() => void refresh()}
                >
                  {msg.common.refresh}
                </Button>
              )
            }
          >
            {issue.failure}
          </Notice>
        </div>
      )}
      {issue?.uncertain && issue.failure !== L.uncertain && (
        <Notice type="warning">{L.uncertain}</Notice>
      )}
      {readback && <Notice type={readback === L.readFailed ? 'error' : 'info'}>{readback}</Notice>}
    </div>
  )

  if (operation.kind === 'delete') {
    return (
      <Modal
        open
        title={M.removeTitle(operation.row.name)}
        width={440}
        onClose={close}
        onOpened={() => (notice.current ?? cancel.current)?.focus()}
        initialFocus={cancel}
        locked={pending}
        footer={
          <div className="flex flex-wrap items-center justify-end gap-2">
            <Button variant="outline" ref={cancel} disabled={pending} onClick={close}>
              {issue?.locked ? msg.common.close : msg.common.cancel}
            </Button>
            {!issue?.locked && (
              <Button variant="destructive" loading={pending} onClick={requestSubmit}>
                {M.remove}
              </Button>
            )}
          </div>
        }
      >
        {content}
      </Modal>
    )
  }
  return (
    <FormModal
      open
      title={row ? M.editTitle : M.addTitle}
      dirty={dirty}
      submitting={pending}
      readOnly={issue?.locked}
      onClose={close}
      onSubmit={requestSubmit}
    >
      {content}
    </FormModal>
  )
}
