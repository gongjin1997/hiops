import type { Me, Navigation } from '@/lib/auth'
import { msg } from '@/i18n'
import type { AcceptanceReport, DeliveryLedgerPage, LedgerEntry } from '@/api/schema'
import { isInstant } from '@/lib/format'
import M from './messages.json'

const platformRead = 'system.environment:read'
const projectRead = 'delivery.project:read'

export function access(env: string, me?: Me, nav?: Navigation) {
  if (
    !me?.user?.id ||
    !env ||
    nav?.environmentId !== env ||
    !nav.permissions?.includes(projectRead)
  )
    return
  const platform =
    Array.isArray(nav.platformPermissions) &&
    nav.platformPermissions.includes(platformRead) &&
    Array.isArray(me.platformPermissions) &&
    me.platformPermissions.includes(platformRead)
  return {
    env,
    platform,
    key: JSON.stringify([
      env,
      me.user.subjectType,
      me.user.id,
      platform,
      [...nav.permissions].sort(),
    ]),
  }
}
export type Access = NonNullable<ReturnType<typeof access>>
export type Filters = { all: boolean; q: string; scenario: string }

const identifier = (v: unknown) =>
  typeof v === 'string' &&
  !!v &&
  v === v.trim() &&
  v !== '.' &&
  v !== '..' &&
  !/[\\/?#\p{Cc}]/u.test(v)

export function checkedPage(
  page: DeliveryLedgerPage,
  env: string,
  all: boolean,
  cursors: string[],
) {
  const seen = new Set<string>()
  if (!Array.isArray(page?.items) || page.items.length > 200) throw new Error(M.failed)
  for (const row of page.items) {
    if (
      !row ||
      ![row.envId, row.projectId, row.id].every(identifier) ||
      !isInstant(row.acceptedAt) ||
      (!all && row.envId !== env) ||
      ![row.product, row.projectName, row.version, row.scenario].every(
        (v) => typeof v === 'string',
      ) ||
      seen.has(row.id)
    )
      throw new Error(M.failed)
    seen.add(row.id)
  }
  const next = page.nextCursor
  if (
    next !== undefined &&
    (typeof next !== 'string' || !next.trim() || !page.items.length || cursors.includes(next))
  ) {
    throw new Error(M.invalidCursor)
  }
  return page
}

export type ReportRef = Pick<LedgerEntry, 'envId' | 'projectId'> &
  Partial<Pick<LedgerEntry, 'id' | 'acceptedAt' | 'planDigest' | 'reportDigest'>>
export function checkedReport(row: ReportRef, report: AcceptanceReport) {
  if (
    !identifier(report?.id) ||
    (row.id && report.id !== row.id) ||
    report.envId !== row.envId ||
    report.projectId !== row.projectId ||
    (row.acceptedAt && report.acceptedAt !== row.acceptedAt) ||
    (row.reportDigest && report.reportDigest !== row.reportDigest) ||
    (row.planDigest && report.planDigest !== row.planDigest)
  ) {
    throw new Error(M.reportFailed)
  }
  return report
}

export type NamedEnvironment = { id: string; name?: string }
export type EnvironmentDisplay = { label: string; title: string }

/**
 * 汇总当前账号有权可见的环境显示名（先按环境编号去重，再识别重名）。
 * 同名环境保留短编号后缀以防混淆；不在此表中的环境由调用方安全回退，不跨权查询。
 */
export function buildEnvironmentDisplayMap(
  lists: ReadonlyArray<ReadonlyArray<NamedEnvironment> | undefined>,
): Map<string, EnvironmentDisplay> {
  const byId = new Map<string, string>()
  for (const list of lists) {
    if (!Array.isArray(list)) continue
    for (const item of list) {
      const id = typeof item?.id === 'string' ? item.id.trim() : ''
      const name = typeof item?.name === 'string' ? item.name.trim() : ''
      if (!id || !name || byId.has(id)) continue
      byId.set(id, name)
    }
  }
  const counts = new Map<string, number>()
  for (const name of byId.values()) {
    counts.set(name, (counts.get(name) ?? 0) + 1)
  }
  const result = new Map<string, EnvironmentDisplay>()
  for (const [id, name] of byId) {
    const dup = (counts.get(name) ?? 0) > 1
    const shortId = id.length > 8 ? id.slice(0, 8) : id
    result.set(id, {
      label: dup ? msg.common.withNote(name, shortId) : name,
      title: msg.common.withNote(name, id),
    })
  }
  return result
}
