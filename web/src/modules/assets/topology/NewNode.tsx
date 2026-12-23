import { useEffect, useLayoutEffect, useRef, useState } from 'react'
import { useLocation, useNavigate } from '@/lib/router'
import { useQueryClient } from '@tanstack/react-query'

import { msg } from '@/i18n'
import { loginUrl } from '@/lib/auth'
import { envApi } from '@/lib/env'
import { api } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import { assetKeys, createTopologyNode, type Host, type TopologyNode } from '../api'
import { loadTreePages } from '../treePages'
import {
  createdId,
  currentRows,
  currentTarget,
  requestBody,
  trim,
  type NodeInput,
  type Target,
} from './create'
import { fields, problemFor, type Problem } from './feedback'
import L from './messages.json'
import { Button, Form, FormModal, Input, Notice, Select, Textarea, toast } from '@/kit'

const B = msg.assets.topology.business
type Props = {
  target: Target
  parent?: TopologyNode
  hosts?: Host[]
  onClose: () => void
  onCreated: (id: string) => void
}

export function NewNode({ target, parent, hosts, onClose, onCreated }: Props) {
  const client = useQueryClient()
  const navigate = useNavigate()
  const location = useLocation()
  const [form] = Form.useForm<NodeInput>()
  const [pending, setPending] = useState(false)
  const [dirty, setDirty] = useState(false)
  const [issue, setIssue] = useState<Problem>()
  const [readback, setReadback] = useState<string>()
  const notice = useRef<HTMLDivElement>(null)
  const active = useRef(false)
  const busy = useRef(false)
  const reading = useRef<AbortController | null>(null)
  const { env } = target
  const current = () => active.current && currentTarget(client, target)
  useLayoutEffect(() => {
    active.current = true
    return () => {
      active.current = false
      reading.current?.abort()
    }
  }, [])
  useEffect(() => {
    if (!issue || pending) return
    const first = issue.fields?.[0]?.name
    if (first) form.scrollToField(first, { focus: true, block: 'center' })
    else notice.current?.focus()
  }, [form, issue, pending])

  function loginIfExpired(error: unknown) {
    if (isApiError(error) && error.status === 401)
      void navigate(loginUrl(location.pathname + location.search), { replace: true })
  }

  // 只在用户选择核对后读取。沿用整树分页，旧主体迟回的 401 也不能触发全局跳转。
  async function refresh() {
    if (!issue?.uncertain || busy.current || !current()) return
    busy.current = true
    const controller = new AbortController()
    reading.current = controller
    setReadback(msg.common.loading)
    try {
      const data = await loadTreePages<TopologyNode>((cursor) => {
        if (!current()) throw new DOMException('Aborted', 'AbortError')
        return api.get(envApi(env, '/cmdb/topology'), {
          query: { cursor, limit: 200 },
          skipAuthRedirect: true,
          signal: controller.signal,
        })
      })
      if (!current()) return
      client.setQueryData(assetKeys.topology(env), data)
      setReadback(L.refreshed)
    } catch (error) {
      if (current()) {
        setReadback(L.failed)
        loginIfExpired(error)
      }
    } finally {
      reading.current = null
      busy.current = false
    }
  }

  async function submit(values: NodeInput) {
    if (busy.current || issue?.locked || !current()) return
    const rows = currentRows(client, target, parent)
    if (!rows) {
      setIssue({ message: L.changed, locked: true })
      return
    }
    const body = requestBody(values, parent)
    const available = new Set(hosts?.map((h) => h.id))
    if (
      body.hostIds?.some(
        (id) => typeof id !== 'string' || !available.has(id) || !trim(id) || id.includes('\0'),
      )
    ) {
      const errors = [{ name: 'hostIds' as const, errors: [L.hostChanged] }]
      form.setFields(errors)
      setIssue({ fields: errors })
      return
    }
    if (new TextEncoder().encode(JSON.stringify(body)).length > 64 * 1024) {
      setIssue({ message: L.limit })
      return
    }
    busy.current = true
    setPending(true)
    setIssue(undefined)
    try {
      const reply = await createTopologyNode(env, body)
      if (!current()) return
      const id = createdId(reply, body, target, rows)
      if (!id || !currentRows(client, target, parent)) {
        setIssue(problemFor(undefined))
        return
      }
      onCreated('biz:' + encodeURIComponent(id))
      void client.invalidateQueries({ queryKey: assetKeys.topology(env), exact: true })
      void toast.success(B.added)
    } catch (error) {
      if (!current()) return
      const problem = problemFor(error)
      if (problem.fields) form.setFields(problem.fields)
      setIssue(problem)
      loginIfExpired(error)
    } finally {
      busy.current = false
      if (active.current) setPending(false)
    }
  }

  function requestSubmit() {
    if (!busy.current && !issue?.locked && current()) form.submit()
  }
  const level = !parent ? 'business' : parent.level === 'business' ? 'cluster' : 'module'
  const validText = (_: unknown, value?: string) =>
    value?.includes('\0') ? Promise.reject(new Error(L.zero)) : Promise.resolve()
  return (
    <FormModal
      open
      title={parent ? B.addChildTitle(parent.name) : B.addTitle}
      submitText={B.add}
      submitting={pending}
      dirty={dirty}
      readOnly={issue?.locked}
      onClose={() => {
        if (!busy.current) onClose()
      }}
      onSubmit={requestSubmit}
    >
      {issue?.message && (
        <div ref={notice} tabIndex={-1}>
          <Notice
            type="error"
            action={
              issue.uncertain && (
                <Button
                  variant="outline"
                  size="sm"
                  disabled={readback === msg.common.loading}
                  onClick={() => void refresh()}
                >
                  {msg.common.refresh}
                </Button>
              )
            }
          >
            {issue.message}
          </Notice>
          {issue.uncertain && issue.message !== L.uncertain && (
            <Notice type="warning">{L.uncertain}</Notice>
          )}
          {readback && <Notice type={readback === L.failed ? 'error' : 'info'}>{readback}</Notice>}
        </div>
      )}
      <Form
        form={form}
        initialValues={{ level }}
        onFinish={submit}
        disabled={pending || issue?.locked}
        validateTrigger="onBlur"
        scrollToFirstError={{ focus: true, block: 'center' }}
        onValuesChange={(changed) => {
          if (busy.current || issue?.locked) return
          setDirty(true)
          setIssue(undefined)
          form.setFields(
            fields
              .filter((name) => Object.hasOwn(changed, name))
              .map((name) => ({ name, errors: [] })),
          )
        }}
      >
        <Form.Item
          name="name"
          label={B.name}
          required
          rules={[
            {
              validator: (_, value?: string) =>
                trim(value ?? '') ? validText(_, value) : Promise.reject(new Error(L.required)),
            },
          ]}
        >
          <Input
            autoFocus
            maxLength={64}
            onEnter={(event) => {
              if (event.nativeEvent.isComposing) return
              event.preventDefault()
              requestSubmit()
            }}
          />
        </Form.Item>
        <Form.Item
          name="parentId"
          label={B.facts.parent}
          getValueProps={() => ({ value: parent?.name ?? B.root })}
        >
          <Input readOnly disabled={pending || (!!issue?.locked && !issue.fields?.length)} />
        </Form.Item>
        <Form.Item name="level" label={B.level}>
          <Select options={Object.entries(B.levels).map(([value, label]) => ({ value, label }))} />
        </Form.Item>
        <Form.Item name="hostIds" label={L.hosts}>
          <Select
            multiple
            maxTags={3}
            clearable
            searchable
            placeholder={L.selectHosts}
            options={
              hosts?.map((h) => ({ value: h.id, label: h.hostName + ' · ' + h.address })) ?? []
            }
          />
        </Form.Item>
        <Form.Item name="description" label={B.description} rules={[{ validator: validText }]}>
          <Textarea rows={3} maxLength={500} />
        </Form.Item>
      </Form>
    </FormModal>
  )
}
