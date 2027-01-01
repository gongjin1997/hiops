import { useLayoutEffect, useRef } from 'react'

import { AccountSelect } from '@/domain/AccountSelect/AccountSelect'
import { accountAccessError, verifyAccount } from '@/domain/AccountSelect/candidates'
import { msg } from '@/i18n'
import { candidates as C } from '@/i18n/zh-CN/features/candidates'
import { useCurrentEnvironment } from '@/lib/env'
import { errorText } from '@/lib/query/action'
import { ApiError, isApiError } from '@/lib/request/errors'
import R from '../registrationMessages.json'
import { Form, Hint, RadioGroup } from '@/kit'

const T = msg.ops.accountChoice
const valid = (id: string) => typeof id === 'string' && /^[a-zA-Z0-9._-]{1,32}$/.test(id)
const field = 'executeUser'

export function registrationError(error: unknown) {
  if (!error || (isApiError(error) && error.fieldErrors.some((f) => f.field === field))) return
  return errorText(error)
}

// 用户名是候选的 id。别名、描述也会命中搜索，写入前必须按本环境的完整 id 重新核对。
export function useRegistrationCheck(env: string) {
  const current = useRef<AbortController | null>(null)
  useLayoutEffect(() => {
    const request = new AbortController()
    current.current = request
    return () => request.abort()
  }, [env])
  return async (choice?: string) => {
    const invalid = (message: string) => new ApiError(422, message, 'VALIDATION_FAILED', { field })
    const signal = current.current?.signal
    if (!signal || signal.aborted) throw invalid(C.closed)
    if (choice === undefined) return
    if (!valid(choice)) throw invalid(R.required)
    try {
      await verifyAccount(env, choice, signal)
    } catch (error) {
      if (signal.aborted) throw invalid(C.closed)
      throw invalid(
        accountAccessError(error) ||
          (isApiError(error) && error.status === 422 ? T.invalid : T.failed),
      )
    }
    if (signal.aborted) throw invalid(C.closed)
    return choice
  }
}

// 选择指定模式后清空下拉仍须补选。只有明确切回默认模式，才能恢复自动登记范围。
function Choice({
  env,
  value,
  onChange,
}: {
  env: string
  value?: string
  onChange?: (choice?: string) => void
}) {
  const current = useCurrentEnvironment().env

  return (
    <div className="flex flex-col gap-2">
      <RadioGroup
        aria-label={R.account}
        value={value !== undefined}
        onChange={(next) => (next ? onChange?.('') : onChange?.(undefined))}
        options={[
          { label: R.defaultRegister, value: false },
          { label: R.choose, value: true },
        ]}
      />
      {value !== undefined ? (
        <>
          <Hint>
            {R.target} · {current?.id === env ? current.name : env}
          </Hint>
          <AccountSelect
            env={env}
            label={R.account}
            value={value || undefined}
            itemDisabled={(item) =>
              item.disabled === true
                ? undefined
                : item.disabled !== false
                  ? C.unavailable
                  : valid(item.id)
                    ? undefined
                    : R.invalid
            }
            onChange={(id, item) => onChange?.(id && item?.disabled === false ? id : '')}
            emptyHint={
              <div className="flex flex-col gap-1">
                <span>{T.empty}</span>
                <span>{T.contact}</span>
              </div>
            }
          />
          <Hint>{R.explicitHelp}</Hint>
        </>
      ) : (
        <Hint>{R.registerDefaultHelp}</Hint>
      )}
    </div>
  )
}

export function RegistrationAccount({ env }: { env: string }) {
  const form = Form.useFormInstance()
  return (
    <Form.Item
      name={field}
      label={R.account}
      validateTrigger={[]}
      rules={[
        {
          validator: (_, v?: string) =>
            v === undefined || valid(v) ? Promise.resolve() : Promise.reject(new Error(R.required)),
        },
      ]}
    >
      <Choice
        env={env}
        onChange={() => {
          if (form.getFieldError(field).length) form.setFields([{ name: field, errors: [] }])
        }}
      />
    </Form.Item>
  )
}
