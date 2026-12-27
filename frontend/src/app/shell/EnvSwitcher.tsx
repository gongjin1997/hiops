// 环境切换器与环境面板（DESIGN.md「环境上下文」「外壳」）。切换后停留在同一个页面；对象详情回到所属列表。
import {
  createContext,
  useContext,
  useEffect,
  useId,
  useMemo,
  useRef,
  useState,
  type KeyboardEvent,
} from 'react'
import { useLocation, useNavigate } from '@/lib/router'

import { Check, ChevronsUpDown, Globe, Search } from 'lucide-react'
import { useQueryClient } from '@tanstack/react-query'
import { msg } from '@/i18n'
import {
  ENV_CLASS_TONE,
  envKeys,
  normalizeEnvClass,
  selectSessionEnvironment,
  sortEnvironments,
  switchEnvPath,
  useEnvironments,
  type Environment,
} from '@/lib/env'
import { enc } from '@/lib/request/client'
import { labelOf } from '@/lib/status'
import { findNav } from '../nav'
import { cn } from '@/lib/utils'
import { Input, Popover, PopoverContent, PopoverTrigger, StatusTag, toast } from '@/kit'

const T = msg.shell
export const SettingsTarget = createContext<string | undefined>(undefined)
export const MemberTarget = createContext<string | undefined>(undefined)

/** 环境类型标签：只标生产、预发布、开发；“自定义”不带信息，不显示（2026-12-12 改）。 */
export function EnvClassTag({ cls }: { cls: string }) {
  const c = normalizeEnvClass(cls)
  if (c === 'custom') return null
  return (
    <StatusTag tone={ENV_CLASS_TONE[c]} icon={false}>
      {T.envClass[c]}
    </StatusTag>
  )
}

export function EnvSwitcher({
  env,
  platform,
  canManage,
  stayWhere,
  onOpen,
}: {
  env: string | undefined
  platform: boolean
  canManage: boolean
  stayWhere?: string
  onOpen?: () => void
}) {
  const target = useContext(MemberTarget)
  const settings = useContext(SettingsTarget)
  const environments = useEnvironments()
  const data = environments.isSuccess ? environments.data : undefined
  const [open, setOpen] = useState(false)
  const [q, setQ] = useState('')
  const [active, setActive] = useState(0)
  const listId = useId()
  const trigger = useRef<HTMLButtonElement>(null)
  const search = useRef<HTMLInputElement>(null)
  const listRef = useRef<HTMLDivElement>(null)
  const navigate = useNavigate()
  const location = useLocation()
  const qc = useQueryClient()
  const current = data?.find((e) => e.id === env)
  const nav = findNav(location.pathname)
  const listPath = nav?.item?.path ?? nav?.group.path ?? null

  const all = useMemo(() => sortEnvironments(data ?? []), [data])
  const list = useMemo(() => {
    const kw = q.trim().toLowerCase()
    return kw
      ? all.filter((e) => e.name.toLowerCase().includes(kw) || e.id.toLowerCase().includes(kw))
      : all
  }, [all, q])

  function changeOpen(next: boolean) {
    setOpen(next)
    setQ('')
    if (next) {
      setActive(
        Math.max(
          0,
          all.findIndex((e) => e.id === env),
        ),
      )
      onOpen?.()
    }
  }

  useEffect(() => {
    const box = listRef.current
    if (open && box && box.scrollHeight > box.clientHeight) {
      const options = box.querySelectorAll<HTMLElement>('[role="option"]')
      options[active]?.scrollIntoView({ block: 'nearest' })
    }
  }, [active, list, open])

  function dismiss() {
    changeOpen(false)
    trigger.current?.focus({ preventScroll: true })
  }

  const choose = (e: Environment) => {
    dismiss()
    if (e.id === env) return
    // 记住“上次使用的环境”失败不影响切换（地址里已经带了环境），但要让人知道
    void selectSessionEnvironment(e.id).catch(() => void toast.warning(T.envPanel.rememberFailed))
    void qc.invalidateQueries({ queryKey: envKeys.list })
    const to = platform
      ? `/console/env/${encodeURIComponent(e.id)}/home`
      : switchEnvPath(location.pathname, location.search, e.id, listPath)
    navigate(to)
  }

  const onKeyDown = (ev: KeyboardEvent) => {
    if (
      ev.nativeEvent.isComposing ||
      (ev.target instanceof Element && ev.target.closest('a') && ev.key !== 'Escape')
    )
      return
    if (ev.key === 'ArrowDown') {
      ev.preventDefault()
      setActive((i) => Math.max(0, Math.min(list.length - 1, i + 1)))
    } else if (ev.key === 'ArrowUp') {
      ev.preventDefault()
      setActive((i) => Math.max(0, i - 1))
    } else if (ev.key === 'Enter') {
      ev.preventDefault()
      const e = list[active]
      if (e) choose(e)
    } else if (ev.key === 'Escape') {
      ev.preventDefault()
      ev.stopPropagation()
      dismiss()
    }
  }

  const activeId = list[active] ? `env-opt-${list[active].id}` : undefined
  const where =
    stayWhere ??
    (nav ? (nav.item ? `${nav.group.label} › ${nav.item.label}` : nav.group.label) : '')
  const linkTo = (href: string, label: string, back = false) => (
    <a
      key={href}
      href={href}
      className="shrink-0 rounded text-foreground underline decoration-foreground/30 underline-offset-4 hover:decoration-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/50"
      onClick={(ev) => {
        ev.preventDefault()
        if (back) dismiss()
        else setOpen(false)
        navigate(href)
      }}
    >
      {label}
    </a>
  )

  return (
    <Popover open={open} onOpenChange={changeOpen}>
      <PopoverTrigger asChild>
        <button
          ref={trigger}
          type="button"
          aria-controls={open ? listId : undefined}
          aria-haspopup="listbox"
          aria-expanded={open}
          title={platform ? T.header.globalHint : undefined}
          className="flex h-8 min-w-0 shrink-0 items-center gap-2 rounded-md px-2 text-sm font-medium text-shell-foreground transition-colors hover:bg-shell-accent focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/50 data-[state=open]:bg-shell-accent max-sm:max-w-[55%] max-sm:shrink"
          onKeyDown={(ev) => {
            if (ev.key === 'ArrowDown' && !open) {
              ev.preventDefault()
              changeOpen(true)
            } else if (open) onKeyDown(ev)
          }}
        >
          {platform ? (
            <Globe className="size-4 shrink-0 text-shell-muted" aria-hidden />
          ) : (
            current && <EnvClassTag cls={current.class} />
          )}
          <span className="max-w-56 truncate">
            {platform ? T.header.global : current?.name || T.envPanel.title}
          </span>
          <ChevronsUpDown className="size-3.5 shrink-0 text-shell-muted" aria-hidden />
        </button>
      </PopoverTrigger>
      <PopoverContent
        align="start"
        className="w-[min(21rem,calc(100vw-1.5rem))] p-0"
        onKeyDown={onKeyDown}
        onOpenAutoFocus={(e) => {
          e.preventDefault()
          ;(search.current ?? listRef.current)?.focus({ preventScroll: true })
        }}
        onCloseAutoFocus={(e) => e.preventDefault()}
      >
        {(data?.length ?? 0) > 8 && (
          <div className="p-1.5 pb-0">
            <Input
              ref={search}
              size="sm"
              leading={<Search aria-hidden />}
              placeholder={T.envPanel.search}
              value={q}
              role="combobox"
              aria-expanded={open}
              aria-controls={listId}
              aria-activedescendant={activeId}
              onChange={(e) => {
                setQ(e.target.value)
                setActive(0)
              }}
              aria-label={T.envPanel.search}
            />
          </div>
        )}
        <div
          ref={listRef}
          id={listId}
          className="max-h-96 overflow-y-auto p-1.5 focus-visible:outline-none"
          role="listbox"
          aria-label={T.envPanel.title}
          tabIndex={0}
          aria-activedescendant={activeId}
        >
          {list.length === 0 && (
            <div className="px-3 py-4 text-center text-13 text-muted-foreground">
              {data?.length ? T.envPanel.noMatch : T.envPanel.empty}
            </div>
          )}
          {list.map((e, i) => {
            const isCurrent = e.id === env
            return (
              <div
                key={e.id}
                id={`env-opt-${e.id}`}
                role="option"
                aria-selected={isCurrent}
                className={cn(
                  'flex h-9 cursor-pointer items-center gap-2 rounded-md px-2.5 text-sm',
                  i === active && 'bg-accent',
                  isCurrent && 'font-medium',
                )}
                onMouseEnter={() => setActive(i)}
                onClick={() => choose(e)}
              >
                <EnvClassTag cls={e.class} />
                <span className="min-w-0 flex-1 truncate">{e.name}</span>
                {e.maintenanceReadOnly && (
                  <span className="shrink-0 text-xs font-normal text-muted-foreground">
                    {T.envPanel.maintenance}
                  </span>
                )}
                <span className="shrink-0 text-xs font-normal text-muted-foreground">
                  {labelOf(T.envRole, e.role, 'shell.envRole')}
                </span>
                <Check className={cn('size-4 shrink-0', !isCurrent && 'invisible')} aria-hidden />
              </div>
            )
          })}
          {data?.length === 1 && !q && (
            <div className="flex items-center gap-2 px-2.5 py-2 text-13 text-muted-foreground">
              <span>{T.envPanel.onlyOne}</span>
              {canManage && linkTo('/console/admin/environments?create=1', T.envPanel.create)}
            </div>
          )}
        </div>
        <div className="flex min-h-10 flex-wrap items-center gap-x-3 gap-y-1 border-t px-3 py-2 text-xs text-muted-foreground">
          <span className="min-w-0 flex-1 truncate">
            {platform || !where ? T.envPanel.goHome : T.envPanel.stayHere(where)}
          </span>
          {!platform &&
            current &&
            !canManage &&
            (['apps', 'files', 'members'] as const).map((section) => {
              const id = section === 'members' ? target : settings
              return id === current.id
                ? linkTo(
                    `/console/admin/environments/${enc(id)}/${section}`,
                    msg.admin.env.sections[section],
                    true,
                  )
                : null
            })}
          {canManage && linkTo('/console/admin/environments', T.envPanel.manage)}
        </div>
      </PopoverContent>
    </Popover>
  )
}
