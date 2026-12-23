import { useState } from 'react'
import { skipToken, useQuery, useQueryClient } from '@tanstack/react-query'

import type { AccountCandidateItem, AccountCandidateListResponse } from '@/api/schema'
import { msg } from '@/i18n'
import { authKeys, useNavigation, type Me, type Navigation } from '@/lib/auth'
import { envApi, envKeys, type Environment } from '@/lib/env'
import { api, itemsOf } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import { appsKeys, type RegisteredScriptOption } from '../api'
import { isApproved } from '../stepInputs'
import L from './messages.json'
import { Hint, RemoteSelect, Select } from '@/kit'

const T = msg.ops.accountChoice
const label = msg.apps.editor.steps.fields.execUser
type Scripts = { items: RegisteredScriptOption[] }
type Props = {
  env: string
  value: string
  scriptId?: string
  locked?: boolean
  invalid?: boolean
  choose: (id: string) => void
}
const actor = (me?: Me) => [me?.user?.subjectType, me?.user?.id]
function scope(env: string, nav?: Navigation, envs?: Environment[], me?: Me) {
  const current = envs?.find((e) => e.id === env)
  if (
    !current ||
    nav?.environmentId !== env ||
    !nav.permissions.includes('deploy.template:write') ||
    !nav.permissions.includes('ops.record:read')
  )
    return
  return JSON.stringify([env, current.appId, ...actor(me)])
}
function binding(id?: string, scripts?: Scripts) {
  if (!id) return ''
  const script = itemsOf(scripts).find((s) => s.id === id)
  if (script && isApproved(script)) return script.executeUser || ''
}

export function StepAccount(props: Props) {
  const { env, value, locked, scriptId } = props
  const nav = useNavigation(env)
  const envs = useQuery<Environment[]>({ queryKey: envKeys.list, queryFn: skipToken })
  const me = useQuery<Me>({ queryKey: authKeys.me, queryFn: skipToken })
  const scripts = useQuery<Scripts>({ queryKey: appsKeys.scripts(env), queryFn: skipToken })
  const key = !nav.error && !me.error && !envs.error && scope(env, nav.data, envs.data, me.data)
  const account = scriptId && scripts.error ? undefined : binding(scriptId, scripts.data)
  if (locked || !key || account === undefined || (account && value === account)) {
    return (
      <div className="flex flex-col gap-1">
        <Select
          aria-label={label}
          disabled
          value={value || undefined}
          placeholder={T.placeholder}
        />
        {!locked && <Hint>{!key ? T.denied : account === undefined ? L.unverified : T.bound}</Hint>}
      </div>
    )
  }
  return (
    <AccountChoice
      {...props}
      key={JSON.stringify([key, scriptId, account])}
      access={key}
      account={account}
    />
  )
}

// 与部署步骤保存校验 IACFileUserRegex 一致。候选 id 已经是用户名。
const valid = (id: string) => /^([A-Za-z_][A-Za-z0-9_.-]{0,31}|[0-9]{1,10})$/.test(id)

// 候选只取 id、名称和禁用信息，其余字段（记录号、口令等）不进页面。
async function readAccounts(env: string, q: string, cursor: string, signal: AbortSignal) {
  const data = await api.get<AccountCandidateListResponse>(
    envApi(env, '/ops/accounts/candidates'),
    {
      signal,
      query: { q, limit: 20, cursor },
    },
  )
  if (
    !Array.isArray(data?.items) ||
    (data.nextCursor != null && typeof data.nextCursor !== 'string')
  )
    throw new Error(T.failed)
  return {
    items: data.items
      .filter((item) => typeof item?.id === 'string' && item.id.trim())
      .map(({ id, name, description, disabled, disabledReason }): AccountCandidateItem => ({
        id,
        name: typeof name === 'string' ? name : '',
        description: typeof description === 'string' ? description : '',
        disabled: disabled !== false,
        disabledReason: typeof disabledReason === 'string' ? disabledReason : '',
      })),
    nextCursor: data.nextCursor,
  }
}
const accessError = (e: unknown) =>
  isApiError(e) && e.status === 403
    ? T.denied
    : isApiError(e) && e.status === 404
      ? T.missing
      : undefined

function AccountChoice({
  env,
  value,
  scriptId,
  access,
  account,
  invalid,
  choose,
}: Props & { access: string; account: string }) {
  const client = useQueryClient()
  // 原值在候选里但已不可选时提示；按值记，改选后自然消失
  const [stale, setStale] = useState<string>()
  // 选中前按缓存里的最新权限、环境和脚本绑定再核对一次：打开下拉后这些可能已经变了
  function select(id: string, item?: AccountCandidateItem) {
    const nav = client.getQueryState<Navigation>(authKeys.navigation(env))
    const envs = client.getQueryState<Environment[]>(envKeys.list)
    const me = client.getQueryState<Me>(authKeys.me)
    const scripts = client.getQueryState<Scripts>(appsKeys.scripts(env))
    if (
      !item ||
      item.disabled ||
      nav?.error ||
      envs?.error ||
      me?.error ||
      (scriptId && scripts?.error) ||
      scope(env, nav?.data, envs?.data, me?.data) !== access ||
      binding(scriptId, scripts?.data) !== account
    )
      return
    choose(id)
  }
  return (
    <div className="flex flex-col gap-1">
      <RemoteSelect<AccountCandidateItem>
        aria-label={label}
        placeholder={T.placeholder}
        clearable={false}
        queryKey={[env, 'apps', 'step-account', access]}
        fetchPage={(q, cursor, signal) => readAccounts(env, q, cursor, signal)}
        itemLabel={(item) =>
          item.name && item.name !== item.id ? item.name + ' (' + item.id + ')' : item.id
        }
        itemDisabled={(item) =>
          item.disabled
            ? undefined
            : !valid(item.id)
              ? L.unavailable
              : account && item.id !== account
                ? L.boundOnly
                : undefined
        }
        deniedText={accessError}
        texts={{ noMatch: T.noMatch, failed: T.failed }}
        emptyHint={T.empty}
        aria-invalid={!!(invalid || account)}
        value={value || undefined}
        onChange={(id, item) => {
          if (id) select(id, item)
        }}
        onLoad={({ items }) => {
          const current = items.find((item) => item.id === value)
          if (current) setStale(current.disabled ? value : undefined)
        }}
      />
      {account && (
        <Hint>
          {L.mismatch} {account}
        </Hint>
      )}
      {stale === value && <Hint>{L.invalid}</Hint>}
    </div>
  )
}
