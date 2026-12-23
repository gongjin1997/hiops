import { envApi } from '@/lib/env'
import { api, enc } from '@/lib/request/client'
import type { Host, SaltBinding, SaltFileRule, SaltMaster } from '../api'
import { candidates, check, InvalidReport, type Context } from '../inspection/requests'
import type { Target } from '../inspection/scope'
import { approved, InvalidJob, payload, readReceipt, sameRule, stamp, type Choice } from './jobs'
import M from './messages.json'

const root = (env: string, suffix: string) => envApi(env, '/salt/' + suffix)

export async function list<T>(ctx: Context, path: string, assetId?: string) {
  if (!ctx.current()) throw new InvalidReport(M.noPermission)
  const data = await api.get<{ items: T[] }>(root(ctx.env, path), {
    signal: ctx.signal,
    expectedStatus: 200,
    query: assetId ? { assetId } : undefined,
  })
  if (!ctx.current() || !Array.isArray(data?.items)) throw new InvalidReport(M.invalid)
  return data.items
}

export function matches(host: Target, item: Pick<Choice, 'assetId' | 'masterId' | 'minionId'>) {
  return (
    host.id === item.assetId &&
    !!host.binding &&
    !host.blocked &&
    !host.nodeId &&
    host.master?.key === String(item.masterId) &&
    host.master.minion === item.minionId
  )
}

export async function choices(ctx: Context, seed: SaltFileRule, inspect: boolean) {
  const [files, bindings, masters] = await Promise.all([
    list<SaltFileRule>(ctx, 'managed-files'),
    list<SaltBinding>(ctx, 'bindings'),
    list<SaltMaster>(ctx, 'masters'),
  ])
  const rows = approved(seed, files, bindings, masters)
  if (!rows.length) throw new InvalidReport(M.changed)
  let available: Choice[]
  if (inspect) {
    const hosts = await candidates(ctx, '', () => {})
    available = rows.filter((row) => hosts.some((h) => matches(h, row)))
  } else {
    // 分发不借用巡检权限。服务端还会在入队前复核资产、通道和当前操作者。
    const hosts = await api.get<{ items: Host[] }>(envApi(ctx.env, '/hosts'), {
      signal: ctx.signal,
      expectedStatus: 200,
    })
    available = rows.filter((r) =>
      hosts.items.some(
        (h) =>
          h.id === r.assetId &&
          h.channelType === 'salt' &&
          !h.retiredAt &&
          h.lifecycleStatus !== 'retired' &&
          !h.goNodeId &&
          h.saltMasterId === r.masterId &&
          h.saltMinionId === r.minionId,
      ),
    )
  }
  if (!available.some((r) => sameRule(r, seed))) throw new InvalidReport(M.none)
  return {
    rows: available,
    limited: files.length >= 200 || bindings.length >= 200 || masters.length >= 100,
  }
}

export type Intent = { key: string; body: ReturnType<typeof payload>; expected: string }
export const intent = (key: string, rows: Choice[], backup: boolean, envName?: string): Intent => ({
  key,
  body: payload(rows, backup, envName),
  expected: stamp(rows, backup),
})

export async function dispatch(ctx: Context, request: Intent) {
  if (!ctx.current()) throw new InvalidJob(M.noPermission)
  const result = await api.post<unknown>(root(ctx.env, 'managed-files/dispatch'), request.body, {
    expectedStatus: 202,
    signal: ctx.signal,
    idempotencyKey: request.key,
  })
  return readReceipt(result, ctx.env, undefined, request.expected)
}

export async function readJob(ctx: Context, id: string, expected?: string) {
  const result = await api.get<unknown>(root(ctx.env, 'managed-files/jobs/' + enc(id)), {
    expectedStatus: 200,
    signal: ctx.signal,
  })
  return readReceipt(result, ctx.env, id, expected)
}

// 文件巡检必须取候选列表的 binding，分发请求中的 bindingVersion 不可代用。
export async function inspect(ctx: Context, selected: SaltBinding[], rule?: SaltFileRule) {
  const [scope, current] = await Promise.all([
    candidates(ctx, '', () => {}),
    list<SaltBinding>(ctx, 'bindings'),
  ])
  const hosts = selected.map((row) => {
    const host = scope.find((h) => matches(h, row))
    const binding = current.find((b) => b.assetId === row.assetId)
    if (
      !host ||
      !binding ||
      binding.bindingVersion !== row.bindingVersion ||
      !matches(host, binding)
    )
      throw new InvalidReport(M.changed)
    return host
  })
  if (!rule) return check(ctx, hosts)
  const [file, masters] = await Promise.all([
    list<SaltFileRule>(ctx, 'managed-files', rule.assetId),
    list<SaltMaster>(ctx, 'masters'),
  ])
  if (
    hosts.length !== 1 ||
    hosts[0].id !== rule.assetId ||
    !file.some((r) => sameRule(r, rule)) ||
    selected[0].bindingVersion !== rule.bindingVersion ||
    !masters.some((m) => m.id === selected[0].masterId && m.revision === rule.masterRevision)
  )
    throw new InvalidReport(M.changed)
  return check(ctx, hosts, { assetId: rule.assetId, ruleVersion: rule.ruleVersion })
}
