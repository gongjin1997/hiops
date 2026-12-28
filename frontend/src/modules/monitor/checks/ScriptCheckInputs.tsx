import type {
  AccountCandidateItem,
  AccountCandidateListResponse,
  ScriptCandidateItem,
  ScriptCandidateListResponse,
} from '@/api/schema'
import { msg } from '@/i18n'
import { envApi } from '@/lib/env'
import { api } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import L from './messages.json'
import { RemoteSelect } from '@/kit'

function readScriptCandidates(env: string, q: string, cursor: string, signal: AbortSignal) {
  return api.get<ScriptCandidateListResponse>(envApi(env, '/ops/scripts/candidates'), {
    query: { q, limit: 20, cursor },
    signal,
  })
}

function readAccountCandidates(env: string, q: string, cursor: string, signal: AbortSignal) {
  return api.get<AccountCandidateListResponse>(envApi(env, '/ops/accounts/candidates'), {
    query: { q, limit: 20, cursor },
    signal,
  })
}

const A = msg.ops.accountChoice

function scriptLabel({ name, id }: Pick<ScriptCandidateItem, 'id' | 'name'>) {
  return name?.trim() || id
}

function scriptAccessError(error: unknown) {
  if (isApiError(error) && error.status === 403) return L.scriptDenied
  if (isApiError(error) && error.status === 404) return L.scriptMissing
  return undefined
}

function accountLabel({ name, id }: Pick<AccountCandidateItem, 'id' | 'name'>) {
  return name?.trim() && name !== id ? `${name} (${id})` : id
}

function accountAccessError(error: unknown) {
  if (isApiError(error) && error.status === 403) return A.denied
  if (isApiError(error) && error.status === 404) return A.missing
  return undefined
}

interface FieldProps {
  id?: string
  env: string
  canReadOps: boolean
  disabled?: boolean
  value?: string
  onChange?: (value: string) => void
}

export function CheckScriptField({
  id,
  env,
  canReadOps,
  disabled,
  value,
  onChange,
  scriptNames,
}: FieldProps & { scriptNames?: Record<string, string> }) {
  const saved = value?.trim()
  return (
    <RemoteSelect<ScriptCandidateItem>
      key={`${env}:${canReadOps ? '1' : '0'}`}
      id={id}
      aria-label={msg.monitor.checks.form.scriptId}
      queryKey={[env, 'ops', 'scriptCandidates']}
      fetchPage={(q, cursor, signal) => readScriptCandidates(env, q, cursor, signal)}
      itemLabel={scriptLabel}
      blockedText={!canReadOps ? L.scriptDenied : undefined}
      deniedText={scriptAccessError}
      texts={{ noMatch: L.scriptNoMatch, failed: L.scriptFailed }}
      emptyHint={<span>{L.scriptEmpty}</span>}
      clearable
      disabled={disabled}
      placeholder={L.scriptPlaceholder}
      value={saved || undefined}
      labels={
        saved
          ? { [saved]: canReadOps ? scriptNames?.[saved] || L.scriptUnresolved : L.scriptDenied }
          : undefined
      }
      onChange={(next, item) => {
        if (!next) onChange?.('')
        else if (item && !item.disabled) onChange?.(item.id)
      }}
    />
  )
}

export function CheckAccountField({ id, env, canReadOps, disabled, value, onChange }: FieldProps) {
  const saved = value?.trim()
  return (
    <RemoteSelect<AccountCandidateItem>
      key={`${env}:${canReadOps ? '1' : '0'}`}
      id={id}
      aria-label={msg.monitor.checks.form.executeUser}
      queryKey={[env, 'ops', 'accountCandidates']}
      fetchPage={(q, cursor, signal) => readAccountCandidates(env, q, cursor, signal)}
      itemLabel={accountLabel}
      blockedText={!canReadOps ? A.denied : undefined}
      deniedText={accountAccessError}
      texts={{ noMatch: A.noMatch, failed: A.failed }}
      emptyHint={<span>{A.empty}</span>}
      clearable
      disabled={disabled}
      placeholder={A.placeholder}
      value={saved || undefined}
      labels={saved ? { [saved]: saved } : undefined}
      onChange={(next, item) => {
        if (!next) onChange?.('')
        else if (item && !item.disabled) onChange?.(item.id)
      }}
    />
  )
}
