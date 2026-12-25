import { ChevronRight, Plus } from 'lucide-react'
import { type KeyboardEvent, type ReactNode, useEffect, useMemo, useRef, useState } from 'react'
import { Spinner } from '@/components/ui/misc'
import { Button } from '@/components/ui/button'
import { msg } from '@/i18n'
import type { Kind } from '@/lib/kind'
import { cn } from '@/lib/utils'
import { KindIcon } from '../display/kind'
import type { ActionDef } from '../overlay/menu'
import { SearchInput } from '../toolbar/toolbar'
import { ItemMenu, sideRow, sideRowOn } from './side-list'

/* 主从页左栏的树：能搜索、能展开收起，方向键移动，回车或空格选中，Shift+F10 打开这一项的菜单。 */

export interface TreeItem {
  key: string
  label: string
  title?: string
  keywords?: string
  count?: number
  /** 对象种类：名称前面放它的图标，不看层级也分得清业务、集群、模块 */
  kind?: Kind
  children: TreeItem[]
}

interface SideTreeProps {
  label: string
  head?: ReactNode
  placeholder: string
  root: TreeItem
  selected: string
  onSelect: (key: string) => void
  menu?: (key: string) => (ActionDef | false | null | undefined)[]
  create?: { label: string; onClick: () => void }
  busy?: boolean
  hidden?: boolean
  countText?: (n: number) => string
  noMatch: string
  notice?: ReactNode
}

function visibleRows(root: TreeItem, q: string, collapsed: Set<string>) {
  const rows: {
    node: TreeItem
    depth: number
    parent?: string
    pos: number
    size: number
    expanded?: boolean
  }[] = []
  const keep = new Set<string>()
  function search(node: TreeItem) {
    for (const child of node.children) search(child)
    if (
      node === root ||
      node.label.toLowerCase().includes(q) ||
      node.keywords?.toLowerCase().includes(q) ||
      node.children.some((c) => keep.has(c.key))
    )
      keep.add(node.key)
  }
  if (q) search(root)
  function visit(nodes: TreeItem[], depth: number, parent?: string) {
    nodes.forEach((node, i) => {
      const children = q ? node.children.filter((c) => keep.has(c.key)) : node.children
      const expanded = children.length ? !collapsed.has(node.key) : undefined
      rows.push({ node, depth, pos: i + 1, size: nodes.length, parent, expanded })
      if (expanded) visit(children, depth + 1, node.key)
    })
  }
  visit([root], 1)
  return { rows, noResults: !!q && keep.size === 1 }
}

/** 摊平后的可见行同时用于方向键和 aria-level；移动焦点不改变选中的项。 */
export function SideTree({
  root,
  label,
  placeholder,
  head,
  selected,
  onSelect,
  menu,
  create,
  busy,
  hidden,
  countText,
  noMatch,
  notice,
}: SideTreeProps) {
  const [search, setSearch] = useState('')
  const [collapsed, setCollapsed] = useState(new Set<string>())
  const [searchCollapsed, setSearchCollapsed] = useState(new Set<string>())
  const [focused, setFocused] = useState(selected)
  const refs = useRef(new Map<string, HTMLDivElement>())
  const q = search.trim().toLowerCase()
  const closed = q ? searchCollapsed : collapsed
  const { rows, noResults } = useMemo(() => visibleRows(root, q, closed), [root, q, closed])
  const visible = (key: string) => rows.some((r) => r.node.key === key)
  const focusKey = visible(focused) ? focused : visible(selected) ? selected : root.key

  useEffect(() => {
    // 地址恢复、浏览器前进后退和新建成功时展开到选中行。
    const path: string[] = []
    function find(node: TreeItem): boolean {
      if (node.key === selected) return true
      if (!node.children.some(find)) return false
      path.push(node.key)
      return true
    }
    if (!find(root)) return
    setCollapsed((prev) =>
      path.some((k) => prev.has(k)) ? new Set([...prev].filter((k) => !path.includes(k))) : prev,
    )
    setFocused(selected)
  }, [selected, root])
  useEffect(() => {
    refs.current.get(selected)?.scrollIntoView?.({ block: 'nearest' })
  }, [selected, root])

  const focus = (key?: string) => {
    if (!key) return
    const el = refs.current.get(key)
    el?.focus({ preventScroll: true })
    el?.scrollIntoView?.({ block: 'nearest' })
  }
  const toggle = (key: string) => {
    const set = q ? setSearchCollapsed : setCollapsed
    set((prev) => {
      const next = new Set(prev)
      if (next.has(key)) next.delete(key)
      else next.add(key)
      return next
    })
  }
  const keys = (e: KeyboardEvent<HTMLDivElement>, i: number) => {
    if (
      e.target !== e.currentTarget ||
      e.altKey ||
      e.metaKey ||
      e.ctrlKey ||
      e.nativeEvent.isComposing
    )
      return
    const { node, expanded, parent } = rows[i]
    switch (e.key) {
      case 'ArrowDown':
        focus(rows[i + 1]?.node.key)
        break
      case 'ArrowUp':
        focus(rows[i - 1]?.node.key)
        break
      case 'Home':
        focus(root.key)
        break
      case 'End':
        focus(rows.at(-1)?.node.key)
        break
      case 'ArrowRight':
        if (expanded === false) toggle(node.key)
        else if (expanded) focus(rows[i + 1]?.node.key)
        break
      case 'ArrowLeft':
        if (expanded) toggle(node.key)
        else focus(parent)
        break
      case 'Enter':
      case ' ':
        onSelect(node.key)
        break
      case 'ContextMenu':
      case 'F10': {
        if (e.key === 'F10' && !e.shiftKey) return
        const button = e.currentTarget.querySelector('button')
        if (!button) return
        button.focus()
        button.dispatchEvent(
          new globalThis.KeyboardEvent('keydown', { key: 'Enter', bubbles: true }),
        )
        break
      }
      default: {
        if ([...e.key].length !== 1) return
        const ordered = [...rows.slice(i + 1), ...rows.slice(0, i + 1)]
        focus(
          ordered.find((r) => r.node.label.toLowerCase().startsWith(e.key.toLowerCase()))?.node.key,
        )
      }
    }
    e.preventDefault()
    e.stopPropagation()
  }

  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <div className="flex shrink-0 flex-col gap-2 p-3 pb-2">
        {head}
        <SearchInput
          value={search}
          onChange={(v) => {
            setSearch(v)
            setSearchCollapsed(new Set())
          }}
          placeholder={placeholder}
          width="100%"
        />
      </div>
      <div className="min-h-0 flex-1 overflow-auto px-2 pb-2 pt-1">
        {notice}
        <div role="tree" hidden={hidden} aria-label={label} aria-busy={!!busy}>
          {rows.map(({ node, depth, pos, size, expanded }, i) => {
            const actions = (menu?.(node.key) ?? []).filter(Boolean) as ActionDef[]
            const current = selected === node.key
            const active = focusKey === node.key
            return (
              <div
                key={node.key}
                role="treeitem"
                aria-label={node.label}
                aria-level={depth}
                aria-posinset={pos}
                aria-setsize={size}
                aria-selected={current}
                aria-expanded={expanded}
                aria-description={
                  node.count == null ? undefined : (countText?.(node.count) ?? String(node.count))
                }
                tabIndex={active ? 0 : -1}
                ref={(el) => {
                  if (el) refs.current.set(node.key, el)
                  else refs.current.delete(node.key)
                }}
                title={node.title ?? node.label}
                className={cn(
                  'group/item min-h-9 cursor-pointer pr-1 outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring/50',
                  sideRow,
                  'gap-1',
                  current && sideRowOn,
                )}
                style={{ paddingLeft: 4 + (depth - 1) * 16 }}
                onFocus={() => setFocused(node.key)}
                onKeyDown={(e) => keys(e, i)}
                onClick={(event) => {
                  // 菜单挂在 body 上，点菜单项的事件也会冒泡到这里
                  if (!event.currentTarget.contains(event.target as Node)) return
                  focus(node.key)
                  onSelect(node.key)
                }}
              >
                <span
                  aria-hidden
                  data-tree-arrow=""
                  className="flex size-6 shrink-0 items-center justify-center rounded text-muted-foreground hover:text-foreground"
                  onClick={
                    expanded === undefined
                      ? undefined
                      : (event) => {
                          event.stopPropagation()
                          focus(node.key)
                          toggle(node.key)
                        }
                  }
                >
                  {i === 0 && busy ? (
                    <Spinner className="[&_svg]:size-3.5" />
                  ) : expanded === undefined ? null : (
                    <ChevronRight
                      className={cn(
                        'size-3.5 transition-transform duration-150',
                        expanded && 'rotate-90',
                      )}
                    />
                  )}
                </span>
                {node.kind && <KindIcon kind={node.kind} className="mr-1" />}
                <span className="min-w-0 flex-1 truncate">{node.label}</span>
                {node.count !== undefined && (
                  <span className="shrink-0 px-1 text-xs font-normal tabular-nums text-muted-foreground">
                    {node.count}
                  </span>
                )}
                {actions.length > 0 ? (
                  <ItemMenu
                    items={actions}
                    label={msg.common.moreOf(node.label)}
                    tabIndex={active ? 0 : -1}
                  />
                ) : (
                  // 没有菜单的行也留出宽度，计数才和别的行对齐
                  menu && <span aria-hidden className="w-7 shrink-0" />
                )}
              </div>
            )
          })}
        </div>
        {!hidden && noResults && (
          <p role="status" className="px-2.5 py-2 text-13 text-muted-foreground">
            {noMatch}
          </p>
        )}
      </div>
      {create && (
        <div className="shrink-0 border-t p-3">
          <Button variant="outline" size="sm" className="w-full" onClick={create.onClick}>
            <Plus aria-hidden />
            {create.label}
          </Button>
        </div>
      )}
    </div>
  )
}
