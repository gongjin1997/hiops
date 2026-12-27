// 账号菜单：放在侧栏底部。四个账号分区直达，外观（浅色、深色、跟随系统）也在这里换。
import { useQueryClient } from '@tanstack/react-query'
import { ChevronsUpDown, LogOut, Monitor, Moon, Sun, SunMoon } from 'lucide-react'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
  DropdownMenuSeparator,
  DropdownMenuSub,
  DropdownMenuSubContent,
  DropdownMenuSubTrigger,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { Avatar } from '@/components/ui/misc'
import { msg } from '@/i18n'
import { authApi, type Actor } from '@/lib/auth'
import { broadcastAuthzSync, resetLastPermVersion } from '@/lib/request/client'
import { useNavigate } from '@/lib/router'
import { setTheme, type Theme, useTheme } from '@/lib/theme'
import { cn } from '@/lib/utils'

const H = msg.shell.header
const SECTIONS = ['profile', 'security', 'sessions', 'tokens'] as const
const THEMES: [Theme, typeof Sun][] = [
  ['light', Sun],
  ['dark', Moon],
  ['system', Monitor],
]

export function UserMenu({
  user,
  collapsed,
  onNavigate,
}: {
  user: Actor | undefined
  collapsed?: boolean
  onNavigate?: () => void
}) {
  const navigate = useNavigate()
  const qc = useQueryClient()
  const theme = useTheme()
  const name = user?.name || user?.username || '?'

  const go = (to: string) => {
    onNavigate?.()
    navigate(to)
  }
  const logout = async () => {
    try {
      await authApi.logout()
    } finally {
      resetLastPermVersion()
      broadcastAuthzSync('session-ended')
      void qc.cancelQueries()
      navigate('/login', { replace: true })
      window.setTimeout(() => qc.clear(), 0)
    }
  }

  return (
    <DropdownMenu modal={false}>
      <DropdownMenuTrigger
        aria-label={H.account}
        className={cn(
          'flex min-w-0 flex-1 items-center gap-2.5 rounded-md p-1.5 text-left transition-colors hover:bg-shell-accent focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/60 data-[state=open]:bg-shell-accent',
          collapsed && 'justify-center',
        )}
      >
        <Avatar name={name} size="sm" />
        {!collapsed && (
          <>
            <span className="min-w-0 flex-1 leading-4">
              <span className="block truncate text-13 font-medium text-shell-foreground">
                {user?.name}
              </span>
              <span className="block truncate text-xs text-shell-muted">{user?.username}</span>
            </span>
            <ChevronsUpDown className="size-4 shrink-0 text-shell-muted" aria-hidden />
          </>
        )}
      </DropdownMenuTrigger>
      <DropdownMenuContent align="start" side={collapsed ? 'right' : 'top'} className="w-56">
        <DropdownMenuLabel className="font-normal">
          <span className="block truncate text-sm font-medium text-foreground">{user?.name}</span>
          <span className="block truncate text-xs text-muted-foreground">{user?.username}</span>
        </DropdownMenuLabel>
        <DropdownMenuSeparator />
        {SECTIONS.map((k) => (
          <DropdownMenuItem key={k} onSelect={() => go(`/account/${k}`)}>
            {msg.account.sections[k]}
          </DropdownMenuItem>
        ))}
        <DropdownMenuSeparator />
        <DropdownMenuSub>
          <DropdownMenuSubTrigger>
            <SunMoon aria-hidden />
            {H.theme}
            <span className="ml-auto text-xs text-muted-foreground">{H.themes[theme]}</span>
          </DropdownMenuSubTrigger>
          <DropdownMenuSubContent className="w-36">
            <DropdownMenuRadioGroup value={theme} onValueChange={(v) => setTheme(v as Theme)}>
              {THEMES.map(([key, Icon]) => (
                <DropdownMenuRadioItem key={key} value={key}>
                  <Icon aria-hidden />
                  {H.themes[key]}
                </DropdownMenuRadioItem>
              ))}
            </DropdownMenuRadioGroup>
          </DropdownMenuSubContent>
        </DropdownMenuSub>
        <DropdownMenuItem onSelect={() => void logout()}>
          <LogOut aria-hidden />
          {H.logout}
        </DropdownMenuItem>
      </DropdownMenuContent>
    </DropdownMenu>
  )
}
