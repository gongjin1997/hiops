import { useEffect, useLayoutEffect, useRef, useState } from 'react'
import { Link, useNavigate } from '@/lib/router'

import type { AccountCandidateItem } from '@/api/schema'
import { msg } from '@/i18n'
import { usePermissions } from '@/lib/auth'
import { envHref } from '@/lib/env'
import { useAction } from '@/lib/query/action'
import { enc } from '@/lib/request/client'
import { ApiError, isApiError } from '@/lib/request/errors'
import { readAccountCandidates, type KernelRun } from './api'
import {
  Button,
  type ConfirmOptions,
  Input,
  RemoteSelect,
  useConfirm,
  useUnsavedGuard,
} from '@/kit'

const T = msg.ops.accountChoice
export type Choice = Pick<AccountCandidateItem, 'id' | 'name'>

function accessError(e: unknown) {
  if (isApiError(e) && e.status === 403) return T.denied
  if (isApiError(e) && e.status === 404) return T.missing
}

function label({ name, id }: Choice) {
  return name?.trim() && name !== id ? `${name} (${id})` : id
}

// 搜索也会命中说明和别名。同一用户名在不同搜索下可能有不同的展示名。
export async function verifyAccount(env: string, id: string, signal: AbortSignal) {
  const seen = new Set<string>()
  let cursor = ''
  do {
    seen.add(cursor)
    const page = await readAccountCandidates(env, id, cursor, signal)
    signal.throwIfAborted()
    const item = page.items.find((row) => row.id === id)
    if (item && !item.disabled) return
    if (item) break
    cursor = page.nextCursor || ''
  } while (cursor && !seen.has(cursor))
  throw new ApiError(422, T.invalid, 'VALIDATION_FAILED', { field: 'executeUser' })
}

export function AccountSelect({
  env,
  value,
  onChange,
  invalid,
  onInvalid,
  busy,
  required,
  label: ariaLabel,
}: {
  required?: { invalid: string; accepts: (id: string) => boolean }
  env: string
  value?: Choice
  onChange: (v?: Choice) => void
  invalid?: string
  onInvalid: (problem: string) => void
  busy: boolean
  label?: string
}) {
  const perms = usePermissions(env)
  const allowed = !perms.error && perms.has('ops.record:read')
  return (
    <>
      <RemoteSelect<AccountCandidateItem>
        key={env}
        aria-label={ariaLabel ?? msg.ops.commands.account}
        queryKey={[env, 'ops', 'accountCandidates']}
        fetchPage={(q, cursor, signal) => readAccountCandidates(env, q, cursor, signal)}
        itemLabel={label}
        itemDisabled={(item) =>
          required && !required.accepts(item.id) ? required.invalid : undefined
        }
        deniedText={accessError}
        texts={{ noMatch: T.noMatch, failed: T.failed }}
        emptyHint={
          <div className="flex flex-col gap-1">
            <span>{T.empty}</span>
            {perms.has('ops.account:write') ? (
              <Link to={envHref(env, 'ops/accounts')}>{T.manage}</Link>
            ) : (
              <span>{T.contact}</span>
            )}
          </div>
        }
        disabled={!allowed || busy}
        placeholder={T.placeholder}
        aria-invalid={!!invalid}
        value={value?.id}
        labels={value ? { [value.id]: label(value) } : undefined}
        onChange={(id, item) => {
          if (!id) onChange()
          else if (item && !item.disabled) onChange({ id: item.id, name: item.name })
        }}
        onLoad={({ items, error }) => {
          if (!value) return
          const denied = accessError(error)
          if (denied || items.find((item) => item.id === value.id)?.disabled)
            onInvalid(denied || required?.invalid || T.invalid)
        }}
      />
      {(!allowed || invalid) && (
        <div className="flex flex-wrap items-center gap-2">
          <span className="text-destructive" role="alert">
            {!allowed ? T.denied : invalid}
          </span>
          {value && !required && (
            <Button variant="link" disabled={busy} onClick={() => onChange()}>
              {T.restore}
            </Button>
          )}
        </div>
      )}
    </>
  )
}

export function useAccountJob(
  env: string,
  options: {
    bound?: string
    dirty: boolean
    success: string
    send: (username?: string, confirmEnvironment?: string) => Promise<KernelRun>
  },
) {
  const navigate = useNavigate()
  const confirm = useConfirm()
  const [choice, setChoice] = useState<Choice>()
  const [invalid, setInvalid] = useState<string>()
  const bound = options.bound?.trim()
  const username = bound || choice?.id
  const active = useRef<AbortController | null>(null)
  const lock = useRef(false)
  const choose = (item?: Choice) => {
    setChoice(item)
    setInvalid(undefined)
  }
  useLayoutEffect(() => {
    const current = new AbortController()
    active.current = current
    return () => current.abort()
  }, [env, bound, choice])
  useEffect(() => {
    if (bound) choose()
  }, [bound])

  const submit = useAction(
    async (confirmEnvironment?: string) => {
      const signal = active.current?.signal
      if (!signal || signal.aborted) throw new Error(T.changed)
      if (!bound && choice) {
        try {
          await verifyAccount(env, choice.id, signal)
        } catch (err) {
          if (signal.aborted) throw new Error(T.changed)
          const problem =
            accessError(err) || (isApiError(err) && err.status === 422 ? T.invalid : undefined)
          if (problem) setInvalid(problem)
          throw new Error(problem || T.failed)
        }
      }
      if (signal.aborted) throw new Error(T.changed)
      return options.send(username, confirmEnvironment)
    },
    { success: options.success },
  )

  useUnsavedGuard((options.dirty || !!choice) && !submit.isSuccess, () => active.current?.abort())
  useEffect(() => {
    if (submit.data) navigate(envHref(env, `ops/runs/${enc(submit.data.id)}`))
  }, [env, navigate, submit.data])
  const start = async (confirmation?: ConfirmOptions, environment?: string) => {
    if (lock.current || (!bound && invalid)) return
    const signal = active.current?.signal
    lock.current = true
    try {
      if (confirmation && !(await confirm(confirmation))) return
      if (!signal || signal.aborted) return
      await submit.mutateAsync(environment).catch((err) => {
        if (signal.aborted || !isApiError(err)) return
        const field = err.fieldErrors.find((f) => f.field === 'executeUser')
        if (field && choice && !bound) setInvalid(field.message || T.invalid)
      })
    } finally {
      lock.current = false
    }
  }
  const field = bound ? (
    <div className="flex flex-col gap-1">
      <Input aria-label={msg.ops.commands.account} value={bound} readOnly />
      <span className="text-13 text-muted-foreground">{T.bound}</span>
    </div>
  ) : (
    <AccountSelect
      env={env}
      value={choice}
      onChange={choose}
      invalid={invalid}
      onInvalid={setInvalid}
      busy={submit.isPending}
    />
  )
  return { field, username, start, busy: submit.isPending, blocked: !bound && !!invalid }
}
