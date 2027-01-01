import { Link } from '@/lib/router'
import { msg } from '@/i18n'
import { usePermissions } from '@/lib/auth'
import { envHref } from '@/lib/env'
import { Button } from '@/kit'
import { AccountSelect } from './AccountSelect'
import { accountAccessError, accountLabel, type Choice } from './candidates'

const T = msg.ops.accountChoice
export function JobAccountField({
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
      <AccountSelect
        env={env}
        label={ariaLabel ?? msg.ops.commands.account}
        itemDisabled={(item) =>
          required && !required.accepts(item.id) ? required.invalid : undefined
        }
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
        invalid={!!invalid}
        value={value?.id}
        labels={value ? { [value.id]: accountLabel(value) } : undefined}
        onChange={(id, item) => {
          if (!id) onChange()
          else if (item && !item.disabled) onChange({ id: item.id, name: item.name })
        }}
        onLoad={({ items, error }) => {
          if (!value) return
          const denied = accountAccessError(error)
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
