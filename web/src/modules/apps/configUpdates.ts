import { useState } from 'react'
import { useInfiniteQuery, useQuery, useQueryClient } from '@tanstack/react-query'
import type {
  ConfigItemCandidateItem,
  ConfigItemCandidateListResponse,
  ConfigLabelCandidateItem,
  ConfigLabelCandidateListResponse,
} from '@/api/schema'
import { authKeys, usePermissions, type Me } from '@/lib/auth'
import { envApi } from '@/lib/env'
import { api } from '@/lib/request/client'
import { isApiError, type FieldError } from '@/lib/request/errors'
import type { StepTypeDescriptor, TemplateParam, TemplateStep } from './api'
import M from './configMessages.json'

export const UPDATE = 'updateConfig'
export type Item = ConfigItemCandidateItem
export type Label = ConfigLabelCandidateItem
export type Selection = Pick<Item, 'key' | 'name' | 'type'> & { pid: string; confId: string }
export type ConfigRow = Selection & { value: string | boolean | number; revision?: number }
const types = ['string', 'json', 'hosts']
export const typeName = (type: string) =>
  type === 'string' ? M.ordinary : type === 'json' ? M.json : M.hosts
const validText = (v: unknown) =>
  typeof v === 'string' &&
  !!v &&
  v === v.trim() &&
  !/[\r\n]/.test(v) &&
  !v.includes(String.fromCharCode(0)) &&
  new TextEncoder().encode(v).length <= 1024

export function registered(t?: StepTypeDescriptor) {
  const fields = t?.inputFields
  return (
    t?.type === UPDATE &&
    !t.deprecated &&
    t.available !== false &&
    !t.unavailableReason &&
    t.targetsHosts === false &&
    Array.isArray(fields) &&
    fields.length === 1 &&
    fields[0]?.key === 'configs' &&
    fields[0].type === 'configUpdates' &&
    fields[0].required === true &&
    !fields[0].unavailableReason
  )
}

export function safeOption(target: Label) {
  return (
    !!target &&
    target.disabled === false &&
    !target.disabledReason &&
    validText(target.id) &&
    validText(target.name) &&
    !['secretValue', 'secretEncB64', 'value', 'body', 'configs'].some((k) =>
      Object.hasOwn(target, k),
    ) &&
    (!('sensitive' in target) || target.sensitive === false)
  )
}
export function safeLabel(target: Label) {
  return safeOption(target) && !target.id.includes('\t') && Array.from(target.id).length <= 128
}
export function eligible(target: Item, label?: string) {
  return (
    safeOption(target) &&
    [target.key, target.labelId, target.labelName].every(validText) &&
    types.includes(target.type) &&
    (!label || target.labelId === label)
  )
}
export const sameTarget = (row: Selection, target: Item) =>
  row.pid === target.id &&
  row.confId === target.labelId &&
  row.name === target.name &&
  row.type === target.type &&
  row.key === target.key

// 只取契约内的五项身份信息。旧值和修订不跨目标沿用。
export function chooseTarget(item: Item, old?: ConfigRow): ConfigRow {
  if (old && sameTarget(old, item)) return old
  return {
    pid: item.id,
    confId: item.labelId,
    key: item.key,
    name: item.name,
    type: item.type,
    value: '',
  }
}

export function updateRows(st: TemplateStep): ConfigRow[] | undefined {
  const cfg = st.config
  if (!cfg || Object.keys(cfg).length !== 1 || !Array.isArray(cfg.configs)) return
  const allowed = ['pid', 'confId', 'name', 'type', 'key', 'value', 'revision']
  if (
    !cfg.configs.every(
      (row) =>
        row &&
        typeof row === 'object' &&
        Object.keys(row).every((k) => allowed.includes(k)) &&
        types.includes(row.type) &&
        [row.pid, row.confId, row.name, row.key].every(validText) &&
        ['string', 'number', 'boolean'].includes(typeof row.value) &&
        (typeof row.value !== 'number' ||
          (Number.isFinite(row.value) && Math.abs(row.value) <= Number.MAX_SAFE_INTEGER)) &&
        (row.revision === undefined || (Number.isSafeInteger(row.revision) && row.revision >= 0)),
    )
  )
    return
  return cfg.configs
}

export function scalarParams(params: TemplateParam[]) {
  return params.filter(
    (p) =>
      !p.sensitive &&
      p.key &&
      !/[{}$]/.test(p.key) &&
      ['string', 'bool'].includes(p.type ?? '') &&
      params.filter((v) => v.key === p.key).length === 1,
  )
}
export function valueError(row: ConfigRow, params: TemplateParam[], component: boolean) {
  const text = String(row.value)
  if (!text.trim()) return M.blank
  if (new TextEncoder().encode(text).length > 65536 || text.includes(String.fromCharCode(0)))
    return M.invalid
  const ref = /^\$\{([^{}$]+)\}$/.exec(text)
  if (ref)
    return component || scalarParams(params).some((p) => p.key === ref[1]) ? undefined : M.reference
  if (text.includes('${') || /\{[{%#]/.test(text)) return M.invalid
  if (row.type === 'string') return
  try {
    const parsed = JSON.parse(text)
    if (row.type === 'json' && parsed && typeof parsed === 'object' && !Array.isArray(parsed))
      return
    if (
      row.type === 'hosts' &&
      Array.isArray(parsed) &&
      parsed.length &&
      parsed.every(
        (n) =>
          typeof n?.hostName === 'string' &&
          n.hostName.trim() &&
          typeof n?.ip === 'string' &&
          n.ip.trim(),
      )
    )
      return
  } catch {
    return M.invalid
  }
  return M.invalid
}
export function invalidPolicy(st: TemplateStep) {
  return (
    !!st.policy?.retryCount ||
    !!st.policy?.failureTolerancePercent ||
    st.policy?.onFailure === 'continue'
  )
}
export const accessDenied = (error: unknown) =>
  isApiError(error) && [401, 403, 404].includes(error.status)
export function problem(error: unknown) {
  if (!isApiError(error)) return M.failed
  if (error.status === 401 || error.status === 403) return M.noAccess
  return error.status === 404 ? M.notFound : M.failed
}

function items(
  env: string,
  labelId: string,
  q: string,
  cursor: string,
  signal: AbortSignal,
  limit: number,
) {
  return api.get<ConfigItemCandidateListResponse>(envApi(env, '/config-center/items/candidates'), {
    query: { labelId: labelId || undefined, q, limit, cursor },
    signal,
  })
}

// 只核对候选元数据。相同 pid 共用一次核对，逐页读取直到全部命中或没有下一页。
async function verify(env: string, ids: string[], signal: AbortSignal) {
  const wanted = new Set(ids)
  const result = new Map<string, Item>()
  const seen = new Set<string>()
  let cursor = ''
  do {
    if (seen.has(cursor)) throw new Error(M.failed)
    seen.add(cursor)
    const page = await items(
      env,
      '',
      ids.length === 1 && ids[0].length <= 256 ? ids[0] : '',
      cursor,
      signal,
      200,
    )
    signal.throwIfAborted()
    for (const item of page.items) {
      if (wanted.has(item.id) && eligible(item)) result.set(item.id, item)
    }
    cursor = page.nextCursor || ''
  } while (cursor && result.size < wanted.size)
  return result
}

export function useConfigOptions(scope: string, env: string, q: string, labelId?: string) {
  return useInfiniteQuery({
    queryKey: [env, 'apps', 'config-candidates', scope, q, labelId ?? null],
    initialPageParam: '',
    retry: false,
    gcTime: 0,
    enabled: labelId !== '',
    queryFn: ({
      signal,
      pageParam,
    }): Promise<ConfigLabelCandidateListResponse | ConfigItemCandidateListResponse> =>
      labelId
        ? items(env, labelId, q, pageParam, signal, 20)
        : api.get<ConfigLabelCandidateListResponse>(
            envApi(env, '/config-center/labels/candidates'),
            { query: { q, limit: 20, cursor: pageParam }, signal },
          ),
    getNextPageParam: (page, _pages, _last, used) =>
      page.nextCursor && !used.includes(page.nextCursor) ? page.nextCursor : undefined,
  })
}

export function useConfigUpdates(
  env: string,
  steps: TemplateStep[],
  scope: string,
  types?: StepTypeDescriptor[],
  readOnly = false,
) {
  const perms = usePermissions(env)
  const actor = useQueryClient().getQueryData<Me>(authKeys.me)?.user?.id
  const allowed =
    !readOnly && !perms.error && perms.has('config.item:read') && perms.has('config.item:write')
  const enabled = allowed && registered(types?.find((t) => t.type === UPDATE))
  const updates = steps.filter((s) => s.type === UPDATE)
  const ids = [...new Set(updates.flatMap((s) => updateRows(s)?.map((r) => r.pid) ?? []))].sort()
  const context = JSON.stringify([env, actor, scope, allowed])
  const [denial, setDenial] = useState<string>()
  const lookup = useQuery({
    queryKey: [env, 'apps', 'config-updates', context, ids],
    enabled: enabled && !!ids.length,
    queryFn: ({ signal }) => verify(env, ids, signal),
    retry: false,
    gcTime: 0,
    staleTime: 0,
    refetchOnWindowFocus: false,
  })
  const busy = enabled && !!ids.length && lookup.isFetching
  const failed = enabled && !!ids.length && (lookup.isError || !!denial)
  const failure = denial || problem(lookup.error)
  const matches = enabled && !failed && !busy ? lookup.data : undefined
  const protectedStep = (s: TemplateStep) => s.type === UPDATE && (!enabled || !updateRows(s))
  const unavailable = updates.some(protectedStep) || failed
  const warning = !updates.length
    ? undefined
    : !allowed
      ? M.forbidden
      : !enabled
        ? M.unavailable
        : updates.some((s) => !updateRows(s))
          ? M.legacy
          : failed
            ? failure
            : undefined

  function validate(params: TemplateParam[], component: boolean): FieldError[] {
    const errors: FieldError[] = []
    steps.forEach((step, i) => {
      if (step.type !== UPDATE) return
      const rows = updateRows(step)
      const add = (path: string, message: string) =>
        errors.push({ field: 'steps[' + i + '].config.configs' + path, message })
      if (!allowed) add('', M.forbidden)
      else if (!enabled) add('', M.unavailable)
      else if (!rows) add('', M.legacy)
      else if (failed || busy) add('', busy ? M.busy : failure)
      else if (invalidPolicy(step)) add('', M.invalidPolicy)
      else if (!rows.length || rows.length > 200) add('', rows.length ? M.limit : M.missing)
      else
        rows.forEach((r, j) => {
          const target = matches?.get(r.pid)
          if (!target || !sameTarget(r, target)) add('[' + j + '].pid', M.unverified)
          else {
            const error = valueError(r, params, component)
            if (error) add('[' + j + '].value', error)
          }
        })
    })
    return errors
  }
  return {
    allowed,
    enabled,
    context,
    busy,
    failed,
    matches,
    protectedStep,
    unavailable,
    warning,
    validate,
    deny: ids.length ? setDenial : undefined,
    retry: () => {
      setDenial(undefined)
      void lookup.refetch()
    },
  }
}
export type ConfigState = ReturnType<typeof useConfigUpdates>
