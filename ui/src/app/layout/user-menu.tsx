import { useNavigate } from '@tanstack/react-router'
import {
  ChevronsUpDown,
  Keyboard,
  KeyRound,
  LogOut,
  Monitor,
  Moon,
  Sun,
  SunMoon,
} from 'lucide-react'
import { useState } from 'react'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
  DropdownMenuSeparator,
  DropdownMenuShortcut,
  DropdownMenuSub,
  DropdownMenuSubContent,
  DropdownMenuSubTrigger,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { Avatar } from '@/components/ui/misc'
import { appConfig } from '@/config/app'
import { themeLabels, type ThemeMode } from '@/lib/theme'
import { cn } from '@/lib/utils'
import { PasswordDialog } from '@/modules/auth/password-form'
import { logout } from '@/modules/auth/session'
import { useAuthStore } from '@/stores/auth'
import { usePreferences } from '@/stores/preferences'
import { roles } from '@/types/dict'
import { openShortcuts } from './shortcuts'

/** 当前用户菜单。sidebar：放在侧栏底部；topbar：窄屏放在顶栏右侧，只显示头像。 */
export function UserMenu({
  variant = 'topbar',
  collapsed,
}: {
  variant?: 'sidebar' | 'topbar'
  collapsed?: boolean
}) {
  const me = useAuthStore((s) => s.me)
  const navigate = useNavigate()
  const theme = usePreferences((s) => s.theme)
  const setTheme = usePreferences((s) => s.setTheme)
  const [password, setPassword] = useState(false)
  const name = me?.user.name || me?.user.username
  const role = roles.label(me?.user.role)
  return (
    <>
      <DropdownMenu>
        {variant === 'sidebar' ? (
          <DropdownMenuTrigger
            aria-label="账号菜单"
            className={cn(
              'flex w-full items-center gap-2.5 rounded-md p-1.5 text-left transition-colors hover:bg-shell-accent focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/60 data-[state=open]:bg-shell-accent',
              collapsed && 'justify-center',
            )}
          >
            <Avatar name={name} size="sm" />
            {!collapsed && (
              <>
                <span className="min-w-0 flex-1 leading-4">
                  <span className="block truncate text-13 font-medium text-shell-foreground">
                    {name}
                  </span>
                  <span className="block truncate text-xs text-shell-muted">{role}</span>
                </span>
                <ChevronsUpDown className="size-4 shrink-0 text-shell-muted" />
              </>
            )}
          </DropdownMenuTrigger>
        ) : (
          <DropdownMenuTrigger
            aria-label="账号菜单"
            className="flex size-9 items-center justify-center rounded-full transition-colors hover:bg-accent focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/40"
          >
            <Avatar name={name} size="sm" />
          </DropdownMenuTrigger>
        )}
        <DropdownMenuContent
          align={variant === 'sidebar' ? 'start' : 'end'}
          side={variant === 'sidebar' ? 'right' : 'bottom'}
          sideOffset={variant === 'sidebar' ? 12 : 6}
          className="w-60"
        >
          <DropdownMenuLabel className="font-normal">
            <div className="truncate text-sm font-medium text-foreground">{name}</div>
            <div className="truncate text-xs text-muted-foreground">
              {me?.user.username} · {role}
            </div>
          </DropdownMenuLabel>
          <DropdownMenuSeparator />
          <DropdownMenuItem onSelect={() => setPassword(true)}>
            <KeyRound />
            修改密码
          </DropdownMenuItem>
          <DropdownMenuSub>
            <DropdownMenuSubTrigger>
              <SunMoon />
              外观
              <span className="ml-auto text-xs text-muted-foreground">{themeLabels[theme]}</span>
            </DropdownMenuSubTrigger>
            <DropdownMenuSubContent className="w-36">
              <DropdownMenuRadioGroup value={theme} onValueChange={(v) => setTheme(v as ThemeMode)}>
                <DropdownMenuRadioItem value="light">
                  <Sun />
                  浅色
                </DropdownMenuRadioItem>
                <DropdownMenuRadioItem value="dark">
                  <Moon />
                  深色
                </DropdownMenuRadioItem>
                <DropdownMenuRadioItem value="system">
                  <Monitor />
                  跟随系统
                </DropdownMenuRadioItem>
              </DropdownMenuRadioGroup>
            </DropdownMenuSubContent>
          </DropdownMenuSub>
          <DropdownMenuItem onSelect={() => openShortcuts()}>
            <Keyboard />
            快捷键
            <DropdownMenuShortcut>?</DropdownMenuShortcut>
          </DropdownMenuItem>
          <DropdownMenuSeparator />
          <DropdownMenuItem
            onSelect={async () => {
              await logout()
              void navigate({ to: appConfig.loginPath })
            }}
          >
            <LogOut />
            退出登录
          </DropdownMenuItem>
          <DropdownMenuSeparator />
          <div className="px-2 py-1 text-xs text-muted-foreground">版本 {me?.version}</div>
        </DropdownMenuContent>
      </DropdownMenu>
      <PasswordDialog open={password} onOpenChange={setPassword} />
    </>
  )
}
