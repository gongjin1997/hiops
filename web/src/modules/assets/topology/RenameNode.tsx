import { useLayoutEffect, useRef, useState } from 'react'
import { useLocation, useNavigate } from '@/lib/router'
import { useQueryClient } from '@tanstack/react-query'

import { msg } from '@/i18n'
import { loginUrl } from '@/lib/auth'
import { envApi } from '@/lib/env'
import { api } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import { assetKeys, renameTopologyNode, type TopologyNode } from '../api'
import { loadTreePages } from '../treePages'
import {
  allowsRename,
  currentRows,
  currentTarget,
  nestedIds,
  trim,
  validUpdatedAt,
  type Target,
} from './create'
import L from './messages.json'
import R from './rename.json'
import { Button, Form, FormModal, Input, Notice, toast } from '@/kit'

const fields = ['id', 'appid', 'name', 'updatedBy', 'updatedAt']
function confirmed(reply: unknown, id: string, name: string, target: Target) {
  if (!reply || typeof reply !== 'object' || Array.isArray(reply)) return false
  const r = reply as Record<string, unknown>
  return (
    Object.keys(r).length === fields.length &&
    fields.every((k) => Object.hasOwn(r, k)) &&
    r.id === id &&
    r.appid === target.appId &&
    r.name === name &&
    r.updatedBy === target.actorId &&
    validUpdatedAt(r.updatedAt)
  )
}

type Props = { target: Target; node: TopologyNode; onClose: () => void; onSaved: () => void }
type Problem = { message: string; refresh?: boolean; field?: 'name' | 'expectedName' }

export function RenameNode({ target, node, onClose, onSaved }: Props) {
  const { env } = target
  const expectedName = trim(node.name)
  const [draft, setDraft] = useState(node.name)
  const [pending, setPending] = useState(false)
  const [problem, setProblem] = useState<Problem>()
  const [result, setResult] = useState<string>()
  const locked = !!problem && problem.field !== 'name'
  const before = useRef<HTMLInputElement>(null)
  const after = useRef<HTMLInputElement>(null)
  const active = useRef(false)
  const busy = useRef(false)
  const reading = useRef<AbortController | null>(null)
  const client = useQueryClient()
  const navigate = useNavigate()
  const location = useLocation()
  const current = () => active.current && currentTarget(client, target)
  useLayoutEffect(() => {
    active.current = true
    return () => {
      active.current = false
      reading.current?.abort()
    }
  }, [])
  useLayoutEffect(() => {
    if (!pending && problem?.field) (problem.field === 'name' ? after : before).current?.focus()
  }, [pending, problem])

  function expired() {
    void navigate(loginUrl(location.pathname + location.search), { replace: true })
  }

  // 只从同一环境完整重读树。写入结果未知时，手动刷新也不替用户确认成功。
  async function readTree(savedName?: string) {
    const controller = new AbortController()
    reading.current = controller
    setResult(undefined)
    try {
      const data = await loadTreePages<TopologyNode>((cursor) => {
        if (!current()) throw new DOMException('Aborted', 'AbortError')
        return api.get(envApi(env, '/cmdb/topology'), {
          query: { cursor, limit: 200 },
          signal: controller.signal,
          skipAuthRedirect: true,
        })
      })
      if (!current()) return
      const latest = data.items.find((r) => r.id === node.id)
      const owned = latest && allowsRename(latest, target, nestedIds(data.items))
      client.setQueryData(assetKeys.topology(env), data)
      if (savedName && owned && latest.name === savedName) {
        onSaved()
        void toast.success(R.done)
        return
      }
      if (savedName) setProblem({ message: R.changed, refresh: true })
      setResult(owned ? R.latest + msg.common.colon + latest.name : R.gone)
    } catch (e) {
      if (!current()) return
      if (isApiError(e) && e.status === 401) {
        expired()
        return
      }
      if (savedName) setProblem({ message: R.unknown, refresh: true })
      setResult(L.failed)
    } finally {
      reading.current = null
    }
  }

  async function save() {
    const name = trim(draft)
    if (!name || name.includes('\0') || name === expectedName) {
      setProblem({
        field: 'name',
        message: !name ? L.required : name === expectedName ? R.same : L.zero,
      })
      return
    }
    const body = { name, expectedName }
    if (new TextEncoder().encode(JSON.stringify(body)).length > 64 * 1024) {
      setProblem({ field: 'name', message: R.size })
      return
    }
    const rows = currentRows(client, target) ?? []
    const row = rows.find((r) => r.id === node.id)
    if (!row || !allowsRename(row, target, nestedIds(rows)) || trim(row.name) !== expectedName) {
      setProblem({ field: 'expectedName', message: R.stale, refresh: true })
      return
    }
    try {
      const reply = await renameTopologyNode(env, node.id, body)
      if (!current()) return
      if (!confirmed(reply, node.id, name, target)) {
        setProblem({ message: R.unknown, refresh: true })
        return
      }
      await readTree(name)
    } catch (e) {
      if (!current()) return
      if (isApiError(e)) {
        if (e.status === 401) {
          expired()
          return
        }
        if (e.status === 403 || e.status === 404) {
          setProblem({ message: e.status === 403 ? L.denied : R.gone })
          return
        }
        if (e.status === 422) {
          const stale = e.fieldErrors.some((f) => f.field === 'expectedName')
          setProblem(
            stale
              ? { field: 'expectedName', message: R.stale, refresh: true }
              : { field: 'name', message: L.invalid },
          )
          return
        }
        if (e.status === 409) {
          const violations = e.details.violations
          const referenced =
            Array.isArray(violations) &&
            violations.some((v) => v?.code === 'topology_name_referenced')
          setProblem({ message: referenced ? R.referenced : R.conflict, refresh: true })
          await readTree()
          return
        }
      }
      setProblem({ message: R.unknown, refresh: true })
    }
  }

  async function run(refresh = false) {
    if (!current() || busy.current || (refresh ? !problem?.refresh : locked)) return
    busy.current = true
    setPending(true)
    try {
      if (refresh) await readTree()
      else await save()
    } finally {
      busy.current = false
      if (active.current) setPending(false)
    }
  }
  return (
    <FormModal
      title={R.title}
      open
      onClose={() => {
        if (!busy.current) onClose()
      }}
      onSubmit={() => void run()}
      submitting={pending}
      readOnly={locked}
      dirty={draft !== node.name}
    >
      {problem && problem.field !== 'name' && (
        <Notice
          type="error"
          action={
            problem.refresh && (
              <Button variant="outline" size="sm" disabled={pending} onClick={() => void run(true)}>
                {msg.common.refresh}
              </Button>
            )
          }
        >
          {problem.field ? L.invalidForm : problem.message}
        </Notice>
      )}
      {result && <Notice type={result === L.failed ? 'error' : 'info'}>{result}</Notice>}
      <Form component={false}>
        <Form.Item
          label={R.before}
          required
          htmlFor="topology-before"
          validateStatus={problem?.field === 'expectedName' ? 'error' : undefined}
          help={problem?.field === 'expectedName' ? problem.message : undefined}
        >
          <Input ref={before} id="topology-before" value={expectedName} readOnly />
        </Form.Item>
        <Form.Item
          label={R.after}
          htmlFor="topology-after"
          required
          validateStatus={problem?.field === 'name' ? 'error' : undefined}
          help={problem?.field === 'name' ? problem.message : undefined}
        >
          <Input
            ref={after}
            id="topology-after"
            autoFocus
            disabled={pending || locked}
            value={draft}
            onChange={(e) => {
              setDraft(e.target.value)
              setProblem(undefined)
            }}
            onEnter={(e) => {
              if (!e.nativeEvent.isComposing) {
                e.preventDefault()
                void run()
              }
            }}
          />
        </Form.Item>
      </Form>
    </FormModal>
  )
}
