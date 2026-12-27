// 页面只按资产编号关联选择和结果。重名、相同地址都不参与去重。
export type Target = {
  id: string
  name: string
  address: string
  binding?: string
  blocked?: string
  nodeId?: string
}

export type Scope = 'all' | 'selected'

export function selectTargets<T extends Target>(hosts: T[], scope: Scope, selected: Set<string>) {
  return scope === 'selected' ? hosts.filter((h) => selected.has(h.id)) : hosts
}

export function filterHosts<T extends Target>(hosts: T[], term: string) {
  const q = term.trim().toLowerCase()
  return q
    ? hosts.filter((h) =>
        [h.id, h.name, h.address, h.nodeId].some((v) => v?.toLowerCase().includes(q)),
      )
    : hosts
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
