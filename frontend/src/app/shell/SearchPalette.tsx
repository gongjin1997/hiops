// 搜索面板（DESIGN.md「外壳」「导航」）：按名称和别名（含重构前的菜单名）匹配页面；空输入显示最近访问和常用页面。
import {
  Fragment,
  useEffect,
  useMemo,
  useRef,
  useState,
  type KeyboardEvent,
  type ReactNode,
} from 'react'
import { useNavigate } from '@/lib/router'

import { CornerDownLeft, History, Search } from 'lucide-react'
import { msg } from '@/i18n'
import { readPref, writePref } from '@/lib/prefs'
import { envHref } from '@/lib/env'
import { findNav, navHref, shortcuts, type NavGroup, type NavLeaf } from '../nav'
import { Modal, Time } from '@/kit'
import { Kbd } from '@/components/ui/misc'
import { cn } from '@/lib/utils'

const T = msg.shell.searchPanel

export interface SearchablePage {
  group: NavGroup
  item: NavLeaf | null
  label: string
  aliases: string[]
}

export interface RecentVisit {
  path: string
  label: string
  at: number
  owner: string
  env: string
}

const RECENT_KEY = 'recentVisits'

function historyFor(owner: string, env: string) {
  const rows = readPref<RecentVisit[]>(RECENT_KEY, [])
  return Array.isArray(rows)
    ? rows.filter(
        (r) =>
          r?.owner === owner &&
          r.env === env &&
          typeof r.label === 'string' &&
          typeof r.path === 'string' &&
          Number.isFinite(r.at),
      )
    : []
}

export function recordVisit(v: Omit<RecentVisit, 'at'>): void {
  const rows = readPref<RecentVisit[]>(RECENT_KEY, [])
  const prior = Array.isArray(rows)
    ? rows.filter((r) => r?.owner === v.owner && r.path !== v.path)
    : []
  writePref(RECENT_KEY, [{ ...v, at: Date.now() }, ...prior].slice(0, 40))
}

export function recentPages(
  owner: string,
  env: string | undefined,
  pages: SearchablePage[],
  permissions: ReadonlySet<string> = new Set(),
) {
  return historyFor(owner, env ?? '')
    .filter((r) => {
      const path = r.path.split(/[?#]/)[0]
      const current = findNav(path)
      if (!current || /[\\]|(?:^|\/)\.{1,2}(?:\/|$)/.test(path)) return false
      if (
        current.group.scope === 'env' &&
        (!env || !path.startsWith('/console/env/' + encodeURIComponent(env) + '/'))
      )
        return false
      const parts = r.path.split(/[?#]/)
      const chosen = shortcuts.find((s) => {
        const [base, query] = s.path.split('?')
        if (!env || path !== envHref(env, base)) return false
        if (!query) return true
        const [key, value] = query.split('=')
        return new URLSearchParams(parts[1]).get(key) === value
      })
      if (chosen && !chosen.required.every((p) => permissions.has(p))) return false
      return pages.some(
        (p) => p.group.key === current.group.key && p.item?.key === current.item?.key,
      )
    })
    .slice(0, 5)
}

function highlight(text: string, q: string): ReactNode {
  if (!q) return text
  const i = text.toLowerCase().indexOf(q.toLowerCase())
  if (i < 0) return text
  return (
    <>
      {text.slice(0, i)}
      <b className="font-semibold">{text.slice(i, i + q.length)}</b>
      {text.slice(i + q.length)}
    </>
  )
}

interface Row {
  key: string
  to: string
  label: ReactNode
  sub?: ReactNode
  trail?: ReactNode
  icon?: ReactNode
}

export function SearchPalette({
  open,
  onClose,
  pages,
  env,
  owner,
  permissions,
}: {
  permissions: ReadonlySet<string>
  owner: string
  open: boolean
  onClose: () => void
  pages: SearchablePage[]
  env: string | undefined
}) {
  const [q, setQ] = useState('')
  const [active, setActive] = useState(0)
  const navigate = useNavigate()
  const inputRef = useRef<HTMLInputElement>(null)
  const composing = useRef(false)

  useEffect(() => {
    if (open) {
      setQ('')
      setActive(0)
    }
  }, [open])

  const sections = useMemo(() => {
    const kw = q.trim()
    const out: { title: string; rows: Row[] }[] = []
    const pageRow = (p: SearchablePage): Row => {
      const Icon = p.group.icon
      return {
        key: `page:${p.item?.key ?? p.group.key}`,
        to: navHref(p.group, p.item, env),
        label: highlight(p.item ? p.label : p.group.label, kw),
        sub: p.item ? p.group.label : undefined,
        icon: <Icon aria-hidden />,
      }
    }
    const actions = env
      ? shortcuts.flatMap(({ parent, label, path, required }) => {
          const page = pages.find((p) => p.item?.key === parent)
          if (!page || !required.every((p) => permissions.has(p))) return []
          const Icon = page.group.icon
          return [
            {
              label,
              create: required.length > 0,
              row: {
                key: 'action:' + path,
                to: envHref(env, path),
                label: highlight(label, kw),
                sub: page.label,
                icon: <Icon aria-hidden />,
              },
            },
          ]
        })
      : []
    if (!kw) {
      const recent = recentPages(owner, env, pages, permissions)
      if (recent.length) {
        out.push({
          title: T.recent,
          rows: recent.map((r) => ({
            key: `recent:${r.path}`,
            to: r.path,
            label: r.label,
            trail: <Time value={r.at} relative />,
            icon: <History aria-hidden />,
          })),
        })
      }
      const priority = [
        'apps.templates',
        'delivery.versions',
        'apps.records',
        'delivery.projects',
        'ops.runs',
      ]
      const pinned = priority.flatMap((key) => pages.filter((p) => p.item?.key === key))
      const common = [
        ...actions.filter((a) => a.create).map((a) => a.row),
        ...Array.from(new Set([...pinned, ...pages]), pageRow),
      ]
      out.push({
        title: T.common,
        rows: common.filter((p) => !recent.some((r) => r.path === p.to)).slice(0, 6),
      })
      return out
    }
    // 名称越像越靠前：名称全同、开头相同、含有；再是整组的页面；旧名字匹配的在最后
    const lower = kw.toLowerCase()
    const hits: { rank: number; row: Row }[] = []
    for (const { row, label } of actions) {
      if (label.includes(lower))
        hits.push({ rank: label === lower ? 0 : label.startsWith(lower) ? 1 : 2, row })
    }
    for (const p of pages) {
      const name = (p.item ? p.label : p.group.label).toLowerCase()
      if (name.includes(lower))
        hits.push({ rank: name === lower ? 0 : name.startsWith(lower) ? 1 : 2, row: pageRow(p) })
      else if (p.group.label.toLowerCase().includes(lower)) hits.push({ rank: 3, row: pageRow(p) })
      else {
        const alias = p.aliases.find((a) => a.toLowerCase().includes(lower))
        if (alias) {
          const old = `${p.group.label} › ${alias}`
          const sub = (
            <>
              {T.oldName('')}
              {highlight(old, kw)}
            </>
          )
          hits.push({ rank: 4, row: { ...pageRow(p), sub } })
        }
      }
    }
    const rows = hits.sort((a, b) => a.rank - b.rank).map((h) => h.row)
    if (rows.length) out.push({ title: T.pages, rows })
    return out
  }, [q, pages, env, owner, permissions])

  const flat = sections.flatMap((sec) => sec.rows)

  const go = (row: Row | undefined) => {
    if (!row) return
    onClose()
    navigate(row.to)
  }

  const onKeyDown = (e: KeyboardEvent) => {
    if (composing.current) return
    if (e.key === 'ArrowDown') {
      e.preventDefault()
      setActive((i) => Math.min(flat.length - 1, i + 1))
    } else if (e.key === 'ArrowUp') {
      e.preventDefault()
      setActive((i) => Math.max(0, i - 1))
    } else if (e.key === 'Enter') {
      e.preventDefault()
      go(flat[active])
    }
  }

  let index = -1
  return (
    <Modal
      open={open}
      onClose={onClose}
      width={640}
      bare
      initialFocus={inputRef}
      aria-label={msg.shell.header.search}
    >
      <div className="flex h-14 shrink-0 items-center gap-3 border-b px-5">
        <Search className="size-[18px] shrink-0 text-muted-foreground" aria-hidden />
        <input
          ref={inputRef}
          className="h-full min-w-0 flex-1 bg-transparent text-base outline-none placeholder:text-muted-foreground"
          value={q}
          placeholder={T.placeholder}
          aria-label={T.placeholder}
          role="combobox"
          aria-expanded
          aria-controls="search-results"
          aria-activedescendant={flat[active] ? `search-option-${active}` : undefined}
          onChange={(e) => {
            setQ(e.target.value)
            setActive(0)
          }}
          onCompositionStart={() => {
            composing.current = true
          }}
          onCompositionEnd={() => {
            composing.current = false
          }}
          onKeyDown={onKeyDown}
        />
        <Kbd>{T.esc}</Kbd>
      </div>
      <div
        className="min-h-0 flex-1 overflow-y-auto p-2 sm:max-h-[26rem]"
        id="search-results"
        role="listbox"
        aria-label={msg.shell.header.search}
      >
        {flat.length === 0 && q.trim() && (
          <div className="px-6 py-10 text-center">
            <div className="font-medium">{T.noResult(q.trim())}</div>
            <div className="mt-1 text-13 text-muted-foreground">{T.noResultHint}</div>
          </div>
        )}
        {sections.map((sec) => (
          <Fragment key={sec.title}>
            <div
              className="px-3 pb-1 pt-2 text-xs font-medium text-muted-foreground"
              role="presentation"
            >
              {sec.title}
            </div>
            {sec.rows.map((r) => {
              index += 1
              const i = index
              return (
                <div
                  key={r.key}
                  id={`search-option-${i}`}
                  role="option"
                  aria-selected={i === active}
                  className={cn(
                    'flex min-h-10 cursor-pointer items-center gap-3 rounded-md px-3 py-1.5 text-sm',
                    i === active && 'bg-fill',
                  )}
                  onMouseEnter={() => setActive(i)}
                  onClick={() => go(r)}
                >
                  {r.icon && (
                    <span className="shrink-0 text-muted-foreground [&_svg]:size-4">{r.icon}</span>
                  )}
                  <div className="min-w-0 flex-1">
                    <div className="truncate">{r.label}</div>
                    {r.sub && <div className="truncate text-xs text-muted-foreground">{r.sub}</div>}
                  </div>
                  {r.trail && (
                    <span className="shrink-0 text-xs text-muted-foreground">{r.trail}</span>
                  )}
                  <CornerDownLeft
                    className={cn(
                      'size-4 shrink-0 text-muted-foreground',
                      i !== active && 'invisible',
                    )}
                    aria-hidden
                  />
                </div>
              )
            })}
          </Fragment>
        ))}
      </div>
      <div className="flex h-10 shrink-0 items-center gap-4 border-t bg-well px-4 text-xs text-muted-foreground max-sm:hidden">
        <span>{T.hintSelect}</span>
        <span>{T.hintOpen}</span>
        <span>{T.hintClose}</span>
        <span className="ml-auto truncate">{T.hintOld}</span>
      </div>
    </Modal>
  )
}
