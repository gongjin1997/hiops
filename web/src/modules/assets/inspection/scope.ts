// 页面只按资产编号关联选择和结果。重名、相同地址、相同主控名称均不参与去重。
export type Target = {
  id: string
  name: string
  address: string
  binding?: string
  blocked?: string
  nodeId?: string
  master?: { key: string; name: string; minion: string }
}

export type Scope = 'all' | 'channel' | 'selected'
export const channelOf = (host: Target) => (host.master ? 'salt:' + host.master.key : 'agent')

export function channels(rows: Target[]) {
  const options = new Map<string, string>()
  for (const h of rows) {
    const key = channelOf(h)
    if (!h.blocked || !options.has(key)) options.set(key, h.master?.name ?? 'Go Agent')
  }
  return Array.from(options, ([value, label]) => ({ value, label }))
}

export function selectTargets<T extends Target>(
  hosts: T[],
  scope: Scope,
  channel: string,
  selected: Set<string>,
): T[] {
  if (scope === 'channel') return hosts.filter((h) => channelOf(h) === channel)
  if (scope === 'selected') return hosts.filter((h) => selected.has(h.id))
  return hosts
}

export function filterHosts<T extends Target>(hosts: T[], term: string, channel?: string) {
  const q = term.trim().toLowerCase()
  return hosts.filter(
    (h) =>
      (!channel || channelOf(h) === channel) &&
      (!q || [h.id, h.name, h.address, h.master?.minion].some((v) => v?.toLowerCase().includes(q))),
  )
}

// 翻页、搜索和筛选只改变当前页勾选，保留其它页按编号选取的主机。
export function changePageSelection(selected: Set<string>, page: Target[], keys: React.Key[]) {
  const next = new Set(selected)
  const checked = new Set(keys.map(String))
  for (const host of page) {
    if (checked.has(host.id)) next.add(host.id)
    else next.delete(host.id)
  }
  return next
}
