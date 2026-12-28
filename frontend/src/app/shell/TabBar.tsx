// 手机底部导航：总览、菜单、搜索、我的四个入口放在屏幕底部，单手拇指够得着。手机上顶栏就不再放菜单和搜索按钮。
import { House, LayoutGrid, Search, UserRound } from 'lucide-react'
import { msg } from '@/i18n'
import { Link, useLocation } from '@/lib/router'

const T = msg.shell.header.tabs
const tab =
  'flex min-w-0 flex-1 flex-col items-center justify-center gap-0.5 text-2xs text-shell-muted transition-colors hover:text-shell-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring aria-[current=page]:font-medium aria-[current=page]:text-shell-foreground data-[active]:font-medium data-[active]:text-shell-foreground [&_svg]:h-7 [&_svg]:w-12 [&_svg]:rounded-full [&_svg]:p-1 [&_svg]:transition-colors aria-[current=page]:[&_svg]:bg-shell-selected data-[active]:[&_svg]:bg-shell-selected'

export function TabBar({
  homeHref,
  onMenu,
  onSearch,
  menuOpen,
}: {
  homeHref: string
  onMenu: () => void
  onSearch: () => void
  menuOpen: boolean
}) {
  const { pathname } = useLocation()
  const atHome = pathname === homeHref
  const atAccount = pathname.startsWith('/account')
  return (
    <nav
      aria-label={T.label}
      className="flex h-[var(--shell-bottom)] shrink-0 border-t border-shell-border bg-shell pb-[env(safe-area-inset-bottom,0px)]"
    >
      <Link to={homeHref} className={tab} aria-current={atHome ? 'page' : undefined}>
        <House aria-hidden />
        <span>{T.home}</span>
      </Link>
      <button
        type="button"
        className={tab}
        onClick={onMenu}
        aria-expanded={menuOpen}
        data-active={!atHome && !atAccount ? '' : undefined}
      >
        <LayoutGrid aria-hidden />
        <span>{T.menu}</span>
      </button>
      <button type="button" className={tab} onClick={onSearch}>
        <Search aria-hidden />
        <span>{T.search}</span>
      </button>
      <Link to="/account/profile" className={tab} aria-current={atAccount ? 'page' : undefined}>
        <UserRound aria-hidden />
        <span>{T.account}</span>
      </Link>
    </nav>
  )
}
