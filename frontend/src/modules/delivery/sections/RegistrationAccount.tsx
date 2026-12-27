import { useLayoutEffect, useRef } from 'react'

import type { AccountCandidateItem, ImportScriptRegistration } from '@/api/schema'
import { msg } from '@/i18n'
import { candidates as C } from '@/i18n/zh-CN/features/candidates'
import { useCurrentEnvironment } from '@/lib/env'
import { errorText } from '@/lib/query/action'
import { ApiError, isApiError } from '@/lib/request/errors'
import { readRegistrationAccounts } from '../api'
import R from '../registrationMessages.json'
import { Form, Hint, RadioGroup, RemoteSelect } from '@/kit'

const T = msg.ops.accountChoice
const valid = (id: string) => typeof id === 'string' && /^[a-zA-Z0-9._-]{1,32}$/.test(id)
const available = (item: AccountCandidateItem) => item.disabled === false && valid(item.id)
const accessError = (e: unknown) =>
  isApiError(e) && e.status === 403
    ? T.denied
    : isApiError(e) && e.status === 404
      ? T.missing
      : undefined
type Field = 'scriptRegistration' | 'executeUser'

export function registrationError(error: unknown, field: Field) {
  if (!error || (isApiError(error) && error.fieldErrors.some((f) => f.field === field))) return
  return errorText(error)
}

// 用户名是候选的 id。别名、描述也会命中搜索，写入前必须按本环境的完整 id 重新核对。
export function useRegistrationCheck(env: string, field: Field) {
  const current = useRef<AbortController | null>(null)
  useLayoutEffect(() => {
    const request = new AbortController()
    current.current = request
    return () => request.abort()
  }, [env, field])
  return async (choice?: ImportScriptRegistration) => {
    const invalid = (message: string) => new ApiError(422, message, 'VALIDATION_FAILED', { field })
    const signal = current.current?.signal
    if (!signal || signal.aborted) throw invalid(C.closed)
    if (choice === undefined) return
    if (choice.environmentId !== env || !valid(choice.executeUser)) throw invalid(R.required)
    const seen = new Set<string>()
    let cursor = ''
    do {
      seen.add(cursor)
      const page = await readRegistrationAccounts(env, choice.executeUser, cursor, signal).catch(
        (error) => {
          throw invalid(signal.aborted ? C.closed : accessError(error) || T.failed)
        },
      )
      if (signal.aborted) throw invalid(C.closed)
      const exact = page.items.find((item) => item.id === choice.executeUser)
      if (exact && available(exact)) return { environmentId: env, executeUser: exact.id }
      if (exact) break
      cursor = page.nextCursor || ''
    } while (cursor && !seen.has(cursor))
    throw invalid(T.invalid)
  }
}

// 名称和用户名不同时写“名称 (用户名)”。接口说可选（disabled 明确为 false）且用户名合法的才能选。
function AccountSelect({
  env,
  value,
  onChange,
}: {
  env: string
  value: string
  onChange: (id: string) => void
}) {
  return (
    <RemoteSelect<AccountCandidateItem>
      aria-label={R.account}
      placeholder={T.placeholder}
      queryKey={[env, 'delivery', 'registration-accounts']}
      fetchPage={(q, cursor, signal) => readRegistrationAccounts(env, q, cursor, signal)}
      itemLabel={(item) =>
        item.name && item.name !== item.id ? `${item.name} (${item.id})` : item.id
      }
      itemDisabled={(item) =>
        item.disabled === true
          ? undefined
          : item.disabled !== false
            ? C.unavailable
            : valid(item.id)
              ? undefined
              : R.invalid
      }
      deniedText={accessError}
      texts={{ noMatch: T.noMatch, failed: T.failed }}
      emptyHint={
        <div className="flex flex-col gap-1">
          <span>{T.empty}</span>
          <span>{T.contact}</span>
        </div>
      }
      value={value || undefined}
      onChange={(id, item) => onChange(id && item && !item.disabled ? id : '')}
    />
  )
}

// 选择指定模式后清空下拉仍须补选。只有明确切回默认模式，才能恢复自动登记范围。
function Choice({
  env,
  importing,
  value,
  onChange,
}: {
  env: string
  importing: boolean
  value?: ImportScriptRegistration
  onChange?: (choice?: ImportScriptRegistration) => void
}) {
  const current = useCurrentEnvironment().env
  const choose = (executeUser: string) => onChange?.({ environmentId: env, executeUser })
  return (
    <div className="flex flex-col gap-2">
      <RadioGroup
        aria-label={R.account}
        value={value !== undefined}
        onChange={(next) => (next ? choose('') : onChange?.(undefined))}
        options={[
          { label: importing ? R.defaultImport : R.defaultRegister, value: false },
          { label: R.choose, value: true },
        ]}
      />
      {value ? (
        <>
          <Hint>
            {R.target} · {current?.id === env ? current.name : env}
          </Hint>
          <AccountSelect env={env} value={value.executeUser} onChange={choose} />
          <Hint>
            {importing && R.shared}
            {R.explicitHelp}
          </Hint>
        </>
      ) : (
        <Hint>{importing ? R.importDefaultHelp : R.registerDefaultHelp}</Hint>
      )}
    </div>
  )
}

export function RegistrationAccount({ env, field }: { env: string; field: Field }) {
  const form = Form.useFormInstance()
  return (
    <Form.Item
      name={field}
      label={R.account}
      validateTrigger={[]}
      rules={[
        {
          validator: (_, v?: ImportScriptRegistration) =>
            v === undefined || (v.environmentId === env && valid(v.executeUser))
              ? Promise.resolve()
              : Promise.reject(new Error(R.required)),
        },
      ]}
    >
      <Choice
        env={env}
        importing={field === 'scriptRegistration'}
        onChange={() => {
          if (form.getFieldError(field).length) form.setFields([{ name: field, errors: [] }])
        }}
      />
    </Form.Item>
  )
}
