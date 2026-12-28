import type { StepInputField } from '@/api/schema'
import { useRef, useState } from 'react'

import { changed, text, type Config } from '../stepInputs'
import { accountIssue, editPassword, writeId } from './accounts'
import M from './messages.json'
import { Button, Field, Hint, Input, PasswordInput } from '@/kit'

export function AccountField({
  config,
  field,
  locked,
  type,
  update,
  error,
  component,
}: {
  config: Config
  field: StepInputField
  locked?: boolean
  type: string
  component: boolean
  update: (config: Config) => void
  error?: string
}) {
  const input = useRef<HTMLInputElement>(null)
  const [revision, reset] = useState(0)
  const { key, required } = field
  if (key === 'password') {
    if (component) return <Hint>{M.noSecret}</Hint>
    const pending = !!writeId(config)
    return (
      <div data-field={key}>
        <Field label={M.password} required={required && !config.passwordSet} error={error}>
          <div className="flex flex-col gap-1">
            {!!config.passwordSet && !field.unavailableReason && !pending && <Hint>{M.saved}</Hint>}
            {field.unavailableReason && <Hint>{field.unavailableReason}</Hint>}
            {!locked && (
              <PasswordInput
                key={revision}
                ref={input}
                toggle={false}
                aria-label={M.password}
                autoComplete="new-password"
                aria-invalid={!!error}
                onChange={(e) => update(editPassword(config, e.target.value))}
              />
            )}
            {!locked && pending && (
              <div className="flex flex-wrap items-center gap-2">
                <Hint>{M.draft}</Hint>
                <Button
                  variant="outline"
                  size="sm"
                  onClick={() => {
                    if (input.current) input.current.value = ''
                    reset((n) => n + 1)
                    update(editPassword(config, ''))
                  }}
                >
                  {M.clear}
                </Button>
              </div>
            )}
          </div>
        </Field>
      </div>
    )
  }
  const label =
    key === 'gid'
      ? M.gid
      : key === 'userName'
        ? M.userName
        : type === 'addUser' || type === 'updateUser'
          ? M.group
          : M.groupName
  const problem = error || accountIssue(key, config[key], false)
  return (
    <div data-field={key}>
      <Field
        label={label}
        required={required || (component && type === 'updateUser' && key === 'groupName')}
        error={problem}
      >
        <Input
          aria-label={label}
          disabled={locked}
          aria-invalid={!!problem}
          value={text(config[key])}
          onChange={(e) => update(changed(config, key, e.target.value))}
        />
        {type === 'updateUser' && key === 'groupName' && !component && <Hint>{M.change}</Hint>}
      </Field>
    </div>
  )
}
