import { useNavigate } from '@tanstack/react-router'
import { useQuery } from '@tanstack/react-query'
import { Clock, LogOut, Rocket, Search, Server } from 'lucide-react'
import { useEffect, useMemo, useState } from 'react'
import { Icon } from '@/components/common/icon'
import { Button } from '@/components/ui/button'
import {
  CommandDialog,
  CommandEmpty,
  CommandGroup,
  CommandInput,
  CommandItem,
  CommandList,
  CommandSeparator,
} from '@/components/ui/command'
import { Kbd } from '@/components/ui/misc'
import { appConfig } from '@/config/app'
import { flattenMenus } from '@/lib/menu'
import { logout } from '@/modules/auth/session'
import { hostsQuery } from '@/modules/hosts/api'
import { installsQuery } from '@/modules/installs/api'
import { useAuthStore } from '@/stores/auth'
import { useEnv } from '@/stores/env'
import { usePreferences } from '@/stores/preferences'

const OPEN_EVENT = 'hiops:open-command'

/** 打开全局搜索，可以带上关键词 */
export function openCommandMenu(query = '') {
  window.dispatchEvent(new CustomEvent(OPEN_EVENT, { detail: query }))
}

/** 全局搜索（Ctrl / ⌘ + K）：按名称找安装和机器、跳转页面、退出登录 */
export function CommandMenu() {
  const [open, setOpen] = useState(false)
  const [search, setSearch] = useState('')
  const navigate = useNavigate()
  const menus = useAuthStore((s) => s.menus)
  const recent = usePreferences((s) => s.recent)
  const pages = useMemo(() => flattenMenus(menus), [menus])
  const env = useEnv()
  const installs = useQuery({ ...installsQuery(env), enabled: open && !!env }).data ?? []
  const hosts = useQuery({ ...hostsQuery(env), enabled: open && !!env }).data ?? []
  const isMac = typeof navigator !== 'undefined' && /Mac|iPhone|iPad/.test(navigator.platform)

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'k') {
        e.preventDefault()
        setOpen((o) => !o)
      }
    }
    // 其他页面可以带着关键词打开搜索：openCommandMenu('主机')
    const onOpen = (e: Event) => {
      setSearch((e as CustomEvent<string>).detail ?? '')
      setOpen(true)
    }
    window.addEventListener('keydown', onKey)
    window.addEventListener(OPEN_EVENT, onOpen)
    return () => {
      window.removeEventListener('keydown', onKey)
      window.removeEventListener(OPEN_EVENT, onOpen)
    }
  }, [])

  const go = (to: string) => {
    setOpen(false)
    void navigate({ to })
  }

  return (
    <>
      <button
        type="button"
        className="hidden h-9 w-64 items-center gap-2 rounded-md border bg-card px-3 text-muted-foreground shadow-xs transition-colors hover:border-border-strong hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/40 md:inline-flex [&_svg]:size-4"
        onClick={() => setOpen(true)}
      >
        <Search />
        <span className="flex-1 text-left text-13">搜安装、机器、页面</span>
        <Kbd>{isMac ? '⌘' : 'Ctrl'} K</Kbd>
      </button>
      <Button
        variant="quiet"
        size="icon-sm"
        className="md:hidden"
        aria-label="搜索"
        onClick={() => setOpen(true)}
      >
        <Search />
      </Button>
      <CommandDialog
        open={open}
        onOpenChange={(o) => {
          setOpen(o)
          if (!o) setSearch('')
        }}
      >
        <CommandInput placeholder="搜安装、机器、页面" value={search} onValueChange={setSearch} />
        <CommandList>
          <CommandEmpty>没有找到</CommandEmpty>
          {recent.length > 0 && (
            <CommandGroup heading="最近访问">
              {recent.slice(0, 4).map((r) => (
                <CommandItem
                  key={`recent-${r.path}`}
                  value={`recent ${r.title} ${r.path}`}
                  onSelect={() => go(r.path)}
                >
                  <Clock className="text-muted-foreground" />
                  {r.title}
                  <span className="ml-auto truncate text-xs text-muted-foreground">{r.path}</span>
                </CommandItem>
              ))}
            </CommandGroup>
          )}
          {installs.length > 0 && (
            <CommandGroup heading="安装">
              {installs.map((i) => (
                <CommandItem
                  key={i.id}
                  value={`install ${i.name} ${i.title} ${i.id}`}
                  onSelect={() => go(`/installs/${i.id}`)}
                >
                  <Rocket className="text-muted-foreground" />
                  {i.name}
                  <span className="ml-auto truncate text-xs text-muted-foreground">
                    {i.title} {i.version || i.target}
                  </span>
                </CommandItem>
              ))}
            </CommandGroup>
          )}
          {hosts.length > 0 && (
            <CommandGroup heading="机器">
              {hosts.map((h) => (
                <CommandItem
                  key={h.id}
                  value={`host ${h.name} ${h.ip} ${h.id}`}
                  onSelect={() => go(`/hosts/${h.id}`)}
                >
                  <Server className="text-muted-foreground" />
                  {h.name}
                  <span className="ml-auto truncate text-xs text-muted-foreground">{h.ip}</span>
                </CommandItem>
              ))}
            </CommandGroup>
          )}
          <CommandGroup heading="页面">
            {pages.map((p) => (
              <CommandItem
                key={p.key}
                value={`${p.trail.join(' ')} ${p.path}`}
                onSelect={() => go(p.path!)}
              >
                <Icon name={p.icon} className="text-muted-foreground" />
                {p.trail.join(' / ')}
              </CommandItem>
            ))}
          </CommandGroup>
          <CommandSeparator />
          <CommandGroup heading="操作">
            <CommandItem
              value="logout 退出登录"
              onSelect={async () => {
                setOpen(false)
                await logout()
                void navigate({ to: appConfig.loginPath })
              }}
            >
              <LogOut className="text-muted-foreground" />
              退出登录
            </CommandItem>
          </CommandGroup>
        </CommandList>
      </CommandDialog>
    </>
  )
}
