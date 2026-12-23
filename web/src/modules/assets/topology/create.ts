import type { QueryClient } from '@tanstack/react-query'
import { authKeys, type Me, type Navigation } from '@/lib/auth'
import { envKeys, type Environment } from '@/lib/env'
import { calendarDay } from '@/lib/format/calendar'
import { assetKeys, type createTopologyNode, type TopologyNode } from '../api'

export type NodeInput = Parameters<typeof createTopologyNode>[1]
export type Target = { env: string; appId: string; actorId: string; key: string }
type Branch = TopologyNode & {
  appId?: unknown
  envId?: unknown
  environmentId?: unknown
  projectId?: unknown
}

export function canCreate(env: string, nav?: Navigation) {
  return (
    !!nav &&
    (nav.environmentId === undefined || nav.environmentId === env) &&
    Array.isArray(nav.permissions) &&
    nav.permissions.includes('cmdb.asset:read') &&
    nav.permissions.includes('cmdb.asset:write')
  )
}

export function targetFor(
  env: string,
  me?: Me,
  nav?: Navigation,
  environments?: Environment[],
): Target | undefined {
  const actor = me?.user
  const matches = Array.isArray(environments)
    ? environments.filter((entry) => entry?.id === env)
    : []
  const appId = matches.length === 1 ? matches[0].appId : undefined
  if (
    !canCreate(env, nav) ||
    typeof actor?.id !== 'string' ||
    !actor.id.trim() ||
    typeof appId !== 'string' ||
    !appId.trim() ||
    appId === 'cmdb_system'
  )
    return
  return {
    env,
    appId,
    actorId: actor.id,
    key: JSON.stringify([env, appId, actor.subjectType, actor.id]),
  }
}

export function currentTarget(client: QueryClient, target: Target) {
  const me = client.getQueryState<Me>(authKeys.me)
  const nav = client.getQueryState<Navigation>(authKeys.navigation(target.env))
  const environments = client.getQueryState<Environment[]>(envKeys.list)
  return (
    !me?.error &&
    !nav?.error &&
    !environments?.error &&
    targetFor(target.env, me?.data, nav?.data, environments?.data)?.key === target.key
  )
}

// 与服务端 strings.TrimSpace 一致。主机编号逐值保留，不去重或排序。
export const trim = (value: string) => value.replace(/^\p{White_Space}+|\p{White_Space}+$/gu, '')
export function requestBody(input: NodeInput, parent?: TopologyNode): NodeInput {
  return {
    name: trim(input.name),
    parentId: parent ? trim(parent.id) : undefined,
    level: input.level == null ? input.level : trim(input.level),
    hostIds: input.hostIds,
    description: input.description == null ? input.description : trim(input.description),
  }
}

function localRow(row: Branch, env: string, appId?: string) {
  const local = (value: unknown, expected?: string) =>
    value == null || value === '' || (!!expected && value === expected)
  return (
    typeof row.id === 'string' &&
    !!row.id &&
    trim(row.id) === row.id &&
    !row.id.includes('\0') &&
    row.appid !== 'cmdb_system' &&
    row.appId !== 'cmdb_system' &&
    local(row.appid, appId) &&
    local(row.appId, appId) &&
    [row.envId, row.environmentId, row.projectId].every((id) => local(id, env))
  )
}

export function allowsChild(row: Branch, env: string, appId?: string) {
  return row.level !== 'module' && localRow(row, env, appId)
}

// 内嵌旧记录可能与独立行同号。整棵树建一次索引，菜单和提交前都排除这些编号。
export function nestedIds(rows: TopologyNode[]) {
  const ids = new Set<string>()
  const pending: unknown[] = []
  for (const row of rows) pending.push(row.child, (row as { children?: unknown }).children)
  while (pending.length) {
    const item = pending.pop()
    if (!item || typeof item !== 'object') continue
    const branch = item as Record<string, unknown>
    for (const id of [branch.id, branch.instId, branch.inst_id])
      if (typeof id === 'string') ids.add(id)
    for (const value of Object.values(branch))
      if (value && typeof value === 'object') pending.push(value)
  }
  return ids
}

type RenameRow = Branch & {
  children?: unknown
  scope?: unknown
  objId?: unknown
  obj_id?: unknown
  builtin?: unknown
  builtIn?: unknown
  isBuiltin?: unknown
  isBuiltIn?: unknown
}

export function allowsRename(row: RenameRow, target: Target, nested: Set<string>) {
  return (
    localRow(row, target.env, target.appId) &&
    (row.appid === target.appId || row.appId === target.appId) &&
    !nested.has(row.id) &&
    !['.', '..', 'all', 'unassigned'].includes(row.id) &&
    !/^(biz|res):/.test(row.id) &&
    [row.child, row.children].every((v) => v == null || (Array.isArray(v) && v.length === 0)) &&
    row.scope !== 0 &&
    row.scope !== '0' &&
    row.objId !== 'm_tenant' &&
    row.obj_id !== 'm_tenant' &&
    [row.builtin, row.builtIn, row.isBuiltin, row.isBuiltIn].every(
      (v) => v == null || v === false || v === 0 || v === 'false' || v === '0' || v === '',
    ) &&
    typeof row.name === 'string' &&
    !!trim(row.name) &&
    !row.name.includes('\0')
  )
}

export function currentRows(client: QueryClient, target: Target, parent?: TopologyNode) {
  const query = client.getQueryState<{ items: TopologyNode[] }>(assetKeys.topology(target.env))
  const items = query?.data?.items
  if (query?.error || query?.fetchStatus !== 'idle' || !Array.isArray(items)) return
  if (parent) {
    const row = items.find((r) => r.id === parent.id)
    if (
      !row ||
      !allowsChild(row, target.env, target.appId) ||
      row.name !== parent.name ||
      row.level !== parent.level ||
      row.parentId !== parent.parentId
    )
      return
  }
  return items
}

const timestamp =
  /^(\d{4}-\d{2}-\d{2})[Tt](?:[01]\d|2[0-3]):[0-5]\d:[0-5]\d(?:\.\d+)?(?:[Zz]|[+-](?:[01]\d|2[0-3]):[0-5]\d)$/

export function validUpdatedAt(value: unknown) {
  const time = typeof value === 'string' && timestamp.exec(value)
  return !!time && !!calendarDay(time[1])
}

// CMDBTopologyNodeResult 只允许这九个必填字段，额外的归属信息也不能忽略。
const receiptKeys = [
  'id',
  'name',
  'parentId',
  'level',
  'hostIds',
  'description',
  'appid',
  'updatedBy',
  'updatedAt',
]

export function createdId(
  reply: unknown,
  body: NodeInput,
  target: Pick<Target, 'appId' | 'actorId'>,
  previous: TopologyNode[],
) {
  if (!reply || typeof reply !== 'object' || Array.isArray(reply)) return
  const r = reply as Record<string, unknown>
  if (
    Object.keys(r).length !== receiptKeys.length ||
    !receiptKeys.every((key) => Object.hasOwn(r, key))
  )
    return
  if (
    typeof r.id !== 'string' ||
    !r.id ||
    trim(r.id) !== r.id ||
    r.id.includes('\0') ||
    r.id === body.parentId ||
    previous.some((item) => item.id === r.id)
  )
    return
  if (
    r.appid !== target.appId ||
    r.updatedBy !== target.actorId ||
    r.name !== trim(body.name) ||
    r.parentId !== trim(body.parentId ?? '') ||
    r.level !== trim(body.level ?? '') ||
    r.description !== trim(body.description ?? '')
  )
    return
  const hosts = r.hostIds
  if (
    body.hostIds == null
      ? hosts !== null
      : !Array.isArray(hosts) ||
        hosts.length !== body.hostIds.length ||
        body.hostIds.some((id, i) => id !== hosts[i])
  )
    return
  if (!validUpdatedAt(r.updatedAt)) return
  return r.id
}
