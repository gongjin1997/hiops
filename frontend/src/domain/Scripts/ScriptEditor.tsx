import { useLayoutEffect, useRef, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { useLocation, useNavigate } from '@/lib/router'

import { msg } from '@/i18n'
import { CodeEditor } from '@/domain/Code/Code'
import { authKeys, loginUrl, type Navigation } from '@/lib/auth'
import { isApiError } from '@/lib/request/errors'
import type { ScriptSummary } from '@/api/schema'
import type { Choice } from '@/domain/AccountSelect/candidates'
import { JobAccountField } from '@/domain/AccountSelect/JobAccountField'
import { scriptCodeLanguage } from './ScriptContent'
import { useScriptContent, scriptQueries, submitScript } from './registry'
import { readRows, rulesForSave, type Row } from './declarations'
import { Rules } from './Rules'
import L from './messages.json'
import { Button, Field, FormDrawer, Input, Notice, Select, toast } from '@/kit'

const S = msg.ops.scripts
type Props = {
  env: string
  initial?: ScriptSummary
  latest?: ScriptSummary[]
  /** 列表里的记录读不全或变了时，重新读列表 */
  refresh?: () => void
  close: () => void
  onSaved?: (script: ScriptSummary) => void
}

export function ScriptEditor(props: Props) {
  const { initial, env, close } = props
  const initialRows = initial ? readRows(initial, env) : []
  const query = useScriptContent(env, initialRows ? initial : undefined)
  if (initial && (!initialRows || !query.data))
    return (
      <FormDrawer
        open
        title={S.editTitle(initial.scriptName)}
        readOnly
        onClose={close}
        onSubmit={close}
      >
        {!initialRows || query.isError ? (
          <Notice
            type="warning"
            action={
              <Button
                variant="outline"
                size="sm"
                onClick={() => {
                  props.refresh?.()
                  close()
                }}
              >
                {msg.common.refresh}
              </Button>
            }
          >
            {initialRows ? L.loadError : L.missing}
          </Notice>
        ) : (
          msg.common.loading
        )}
      </FormDrawer>
    )
  return <Editor {...props} initialContent={query.data} initialRows={initialRows ?? []} />
}

function Editor({
  env,
  initial,
  initialContent,
  latest,
  close,
  onSaved,
  initialRows,
}: Props & { initialContent?: string; initialRows: Row[] }) {
  const client = useQueryClient()
  const location = useLocation()
  const navigate = useNavigate()
  const [rows, setRows] = useState(initialRows)
  const [name, setName] = useState(initial?.scriptName ?? '')
  const [desc, setDesc] = useState(initial?.scriptDesc ?? '')
  const [type, setType] = useState(initial?.type ?? 'shell')
  const [account, setAccount] = useState<Choice | undefined>(() =>
    initial?.executeUser ? { id: initial.executeUser, name: initial.executeUser } : undefined,
  )
  const [accountInvalid, setAccountInvalid] = useState<string>()
  const [content, setContent] = useState(
    initialContent ?? '#!/usr/bin/env bash\nset -euo pipefail\n',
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
  const [conflict, setConflict] = useState(false)
  const [error, setError] = useState('')
  const pending = useRef<AbortController | null>(null)
  useLayoutEffect(() => () => pending.current?.abort(), [])

  const title = initial ? S.editTitle(initial.scriptName) : S.add
  const changed =
    conflict ||
    (!!initial &&
      JSON.stringify(latest?.find((s) => s.id === initial.id)) !== JSON.stringify(initial))
  const allowed = () => {
    const nav = client.getQueryState<Navigation>(authKeys.navigation(env))
    return (
      !nav?.error &&
      nav?.data?.environmentId === env &&
      ['ops.record:read', 'ops.script:write'].every((p) => nav.data?.permissions.includes(p))
    )
  }
  const refreshRegistry = () => {
    for (const queryKey of scriptQueries(env)) void client.invalidateQueries({ queryKey })
  }
  const save = async () => {
    if (changed || pending.current || !allowed() || accountInvalid) return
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
        initial,
        {
          scriptName: name.trim(),
          scriptDesc: desc,
          type: scriptCodeLanguage(type),
          content,
          executeUser: account?.id ?? '',
          paramRules,
          grade:
            initial?.grade === 'danger' || initial?.grade === 'update' ? initial.grade : 'ordinary',
        },
        signal,
      )
      if (signal.aborted || !allowed()) return
      if (
        !result ||
        result.content !== content ||
        (initial && result.id !== initial.id) ||
        !readRows(result, env)
      ) {
        setError(L.response)
        return
      }
      const { content: _body, ...summary } = result
      onSaved?.(summary)
      close()
      void toast.success(S.saved)
      refreshRegistry()
    } catch (e) {
      if (signal.aborted || !allowed()) return
      if (isApiError(e) && e.status === 401) {
        void navigate(loginUrl(location.pathname + location.search), { replace: true })
      } else if (isApiError(e) && initial && e.status === 409) {
        setConflict(true)
        refreshRegistry()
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
      submitDisabled={changed}
      error={changed ? L.changed : error}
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
