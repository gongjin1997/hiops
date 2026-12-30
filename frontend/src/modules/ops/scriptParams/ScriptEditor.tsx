import { useLayoutEffect, useRef, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { useLocation, useNavigate } from '@/lib/router'

import { msg } from '@/i18n'
import { CodeEditor } from '@/domain/Code/Code'
import { authKeys, loginUrl, type Navigation } from '@/lib/auth'
import { isApiError } from '@/lib/request/errors'
import { opsKeys, type OpsScript } from '../api'
import type { Choice } from '@/domain/AccountSelect/candidates'
import { JobAccountField } from '../JobAccount'
import { scriptCodeLanguage } from '../util'
import { readRows, rulesForSave, type Row } from '@/domain/Scripts/declarations'
import { Rules } from './Rules'
import { submitScript } from './registry'
import L from './messages.json'
import { Button, Field, FormDrawer, Input, Notice, Select, toast } from '@/kit'

const S = msg.ops.scripts
type Props = {
  env: string
  initial?: OpsScript
  latest?: OpsScript[]
  /** 列表里的记录读不全或变了时，重新读列表 */
  refresh: () => void
  close: () => void
}

export function ScriptEditor({ env, initial, latest, refresh, close }: Props) {
  const client = useQueryClient()
  const location = useLocation()
  const navigate = useNavigate()
  const [rows, setRows] = useState<Row[] | undefined>(() => (initial ? readRows(initial, env) : []))
  const [name, setName] = useState(initial?.scriptName ?? '')
  const [desc, setDesc] = useState(initial?.scriptDesc ?? '')
  const [type, setType] = useState(initial?.type ?? 'shell')
  const [account, setAccount] = useState<Choice | undefined>(() =>
    initial?.executeUser ? { id: initial.executeUser, name: initial.executeUser } : undefined,
  )
  const [accountInvalid, setAccountInvalid] = useState<string>()
  const [content, setContent] = useState(
    initial?.content ?? '#!/usr/bin/env bash\nset -euo pipefail\n',
  )
  const [original] = useState({ rows, name, desc, type, user: account?.id, content })
  const dirty =
    original.rows !== rows ||
    original.name !== name ||
    original.desc !== desc ||
    original.type !== type ||
    original.user !== account?.id ||
    original.content !== content
  const [tried, setTried] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const pending = useRef<AbortController | null>(null)
  useLayoutEffect(() => () => pending.current?.abort(), [])

  const title = initial ? S.editTitle(initial.scriptName) : S.addTitle
  const changed =
    !!initial &&
    JSON.stringify(latest?.find((s) => s.id === initial.id)) !== JSON.stringify(initial)
  if (!rows || changed)
    return (
      <FormDrawer open title={title} readOnly onClose={close} onSubmit={close}>
        <Notice
          type="warning"
          action={
            <Button
              variant="outline"
              size="sm"
              onClick={() => {
                refresh()
                close()
              }}
            >
              {msg.common.refresh}
            </Button>
          }
        >
          {changed ? L.changed : L.missing}
        </Notice>
      </FormDrawer>
    )

  const allowed = () => {
    const nav = client.getQueryState<Navigation>(authKeys.navigation(env))
    return (
      !nav?.error &&
      nav?.data?.environmentId === env &&
      ['ops.record:read', 'ops.script:write'].every((p) => nav.data?.permissions.includes(p))
    )
  }
  const save = async () => {
    if (pending.current || !allowed() || accountInvalid) return
    setTried(true)
    setError('')
    const paramRules = rulesForSave(rows)
    if (!paramRules || !name.trim() || !content.trim()) return
    const controller = new AbortController()
    const { signal } = controller
    pending.current = controller
    setBusy(true)
    try {
      const result = await submitScript(
        env,
        initial?.id,
        {
          scriptName: name.trim(),
          scriptDesc: desc,
          type,
          content,
          executeUser: account?.id ?? '',
          paramRules,
          grade: initial?.grade ?? 'ordinary',
        },
        signal,
      )
      if (signal.aborted || !allowed()) return
      if (!result || (initial && result.id !== initial.id) || !readRows(result, env)) {
        setError(L.response)
        return
      }
      close()
      void toast.success(S.saved)
      void client.invalidateQueries({ queryKey: opsKeys.scripts(env) })
    } catch (e) {
      if (signal.aborted || !allowed()) return
      if (isApiError(e) && e.status === 401) {
        void navigate(loginUrl(location.pathname + location.search), { replace: true })
      } else if (isApiError(e) && [403, 404].includes(e.status)) {
        setError(L.denied)
        void client.invalidateQueries({ queryKey: authKeys.navigation(env) })
      } else {
        if (isApiError(e) && e.status === 422) {
          const field = e.fieldErrors.find((f) => f.field === 'executeUser')
          if (field) setAccountInvalid(field.message || msg.ops.accountChoice.invalid)
        }
        setError(
          isApiError(e) && [400, 409, 422].includes(e.status) ? e.message || L.failed : L.unknown,
        )
      }
    } finally {
      pending.current = null
      if (!signal.aborted) setBusy(false)
    }
  }
  const display = content.replace(/\r\n?/g, '\n')
  return (
    <FormDrawer
      open
      title={title}
      submitText={initial ? msg.common.save : msg.common.create}
      dirty={dirty}
      size={720}
      submitting={busy}
      error={error}
      onClose={close}
      onSubmit={() => void save()}
    >
      <div className="flex flex-col gap-4">
        <div className="grid grid-cols-12 gap-x-6 gap-y-5">
          <div className="col-span-12 min-w-0 lg:col-span-6">
            <Field
              label={S.name}
              required
              error={tried && !name.trim() ? msg.common.fieldRequired(S.name) : undefined}
            >
              <Input
                aria-label={S.name}
                value={name}
                disabled={busy}
                onChange={(e) => setName(e.target.value)}
              />
            </Field>
          </div>
          <div className="col-span-12 min-w-0 lg:col-span-6">
            <Field label={S.type} required>
              <Select
                aria-label={S.type}
                disabled={busy}
                value={type}
                onChange={setType}
                options={Object.entries(S.types).map(([value, label]) => ({ value, label }))}
              />
            </Field>
          </div>
        </div>
        <div className="grid grid-cols-12 gap-x-6 gap-y-5">
          <div className="col-span-12 min-w-0 lg:col-span-6">
            <Field label={S.execUser}>
              <JobAccountField
                env={env}
                label={S.execUser}
                value={account}
                onChange={(next) => {
                  setAccount(next)
                  setAccountInvalid(undefined)
                  setError('')
                }}
                invalid={accountInvalid}
                onInvalid={setAccountInvalid}
                busy={busy}
              />
            </Field>
          </div>
          <div className="col-span-12 min-w-0 lg:col-span-6">
            <Field label={S.description}>
              <Input
                aria-label={S.description}
                disabled={busy}
                value={desc}
                onChange={(e) => setDesc(e.target.value)}
              />
            </Field>
          </div>
        </div>
        <Rules
          rows={rows}
          change={(next) => {
            setRows(next)
            setError('')
          }}
          tried={tried}
          busy={busy}
        />
        <Field
          label={S.content}
          required
          error={tried && !content.trim() ? msg.common.fieldRequired(S.content) : undefined}
        >
          <CodeEditor
            value={display}
            onChange={(v) => {
              if (!busy && v !== display) setContent(v)
            }}
            language={scriptCodeLanguage(type)}
            readOnly={busy}
            ariaLabel={S.content}
            minHeight={320}
            placeholder={msg.common.scriptPlaceholder}
          />
        </Field>
      </div>
    </FormDrawer>
  )
}
