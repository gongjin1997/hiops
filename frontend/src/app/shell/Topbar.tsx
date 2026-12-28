// 顶栏：环境 / 分组 / 页面 / 对象，连成一条路径，最后一段就是页面标题（h1）。右侧是现场信息、搜索和帮助。
// 分组那一级点开是同组的页面，可以直接跳过去；页面那一级在详情里点回列表。
// 环境放在路径的第一段：和地址 /console/env/:env/… 的层级一致，侧栏收起时也一直看得见。生产环境在顶边加一条红线。
import { Fragment } from 'react'
import { Check, ChevronDown, ChevronRight, PanelLeft, Search } from 'lucide-react'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { Kbd } from '@/components/ui/misc'
import { msg } from '@/i18n'
import { IconButton } from '@/kit'
import type { Crumb } from '@/lib/page/meta'
import { Link } from '@/lib/router'
import { cn } from '@/lib/utils'
import { EnvSwitcher } from './EnvSwitcher'
import { HelpMenu } from './HelpMenu'
import { SiteInfo } from './SiteInfo'

const H = msg.shell.header
const isMac = typeof navigator !== 'undefined' && /Mac|iPhone|iPad/.test(navigator.platform)

export interface TopbarProps {
  crumbs: Crumb[]
  env: string | undefined
  platform: boolean
  production: boolean
  canManageEnvs: boolean
  stayWhere?: string
  /** 窄屏时出现，打开导航抽屉 */
  onOpenNav?: () => void
  onOpenSearch: () => void
  onOpenEnvSwitcher?: () => void
}

export function Topbar({
  crumbs,
  env,
  platform,
  production,
  canManageEnvs,
  stayWhere,
  onOpenNav,
  onOpenSearch,
  onOpenEnvSwitcher,
}: TopbarProps) {
  const last = crumbs[crumbs.length - 1]
  const parents = crumbs.slice(0, -1)
  return (
    <header
      data-production={production ? '' : undefined}
      className={cn(
        // 和画布同色、不画底线：内容是一张张卡片，自己有边
        'relative z-30 flex h-14 shrink-0 items-center gap-2 bg-background px-3 md:gap-3 md:px-4',
        production && 'shadow-[inset_0_2px_0_hsl(var(--destructive))]',
      )}
    >
      {onOpenNav && (
        <IconButton
          label={H.openNav}
          icon={<PanelLeft aria-hidden />}
          onClick={onOpenNav}
          className="max-md:hidden"
        />
      )}
      <div className="flex min-w-0 flex-1 items-center gap-1">
        <EnvSwitcher
          env={env}
          platform={platform}
          canManage={canManageEnvs}
          stayWhere={stayWhere}
          onOpen={onOpenEnvSwitcher}
        />
        {last && (
          <nav
            aria-label={H.breadcrumb}
            className="flex min-w-0 items-center gap-1 text-13 text-shell-muted"
          >
            {parents.map((c, i) => (
              <Fragment key={`${c.label}-${i}`}>
                <Separator className="max-lg:hidden" />
                {c.menu ? (
                  <LevelMenu label={c.label} items={c.menu} />
                ) : c.to ? (
                  <Link to={c.to} className={level}>
                    <span className="truncate">{c.label}</span>
                  </Link>
                ) : (
                  <span className="shrink-0 px-1.5 max-lg:hidden">{c.label}</span>
                )}
              </Fragment>
            ))}
            <Separator className="max-sm:hidden" />
            <h1
              title={last.label}
              className="min-w-0 truncate px-1.5 text-sm font-medium text-foreground"
            >
              {last.label}
            </h1>
          </nav>
        )}
      </div>
      <div className="flex shrink-0 items-center gap-1">
        <SiteInfo />
        <button
          type="button"
          onClick={onOpenSearch}
          aria-label={H.search}
          aria-keyshortcuts={isMac ? 'Meta+K' : 'Control+K'}
          className="flex h-8 items-center gap-2 rounded-md border border-input bg-card px-2.5 text-13 text-muted-foreground transition-colors hover:border-input-hover hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring max-md:hidden lg:w-44"
        >
          <Search className="size-4 shrink-0" aria-hidden />
          <span className="flex-1 text-left max-lg:sr-only">{H.search}</span>
          <Kbd className="max-lg:hidden">{isMac ? H.searchShortcutMac : H.searchShortcut}</Kbd>
        </button>
        <HelpMenu />
      </div>
    </header>
  )
}

/** 路径上能点的一级：大小一样，悬停有浅底 */
const level =
  'inline-flex h-8 min-w-0 shrink items-center gap-1 rounded-md px-1.5 transition-colors hover:bg-shell-accent hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring max-lg:hidden'

/** 分组那一级：点开是同组里看得到的页面，当前页打勾。 */
function LevelMenu({ label, items }: { label: string; items: NonNullable<Crumb['menu']> }) {
  return (
    <DropdownMenu modal={false}>
      <DropdownMenuTrigger
        className={cn(level, 'data-[state=open]:bg-shell-accent data-[state=open]:text-foreground')}
      >
        <span className="truncate">{label}</span>
        <ChevronDown aria-hidden className="size-3 shrink-0 opacity-60" />
      </DropdownMenuTrigger>
      <DropdownMenuContent align="start" className="min-w-44">
        {items.map((it) => (
          <DropdownMenuItem key={it.to} asChild>
            <Link
              to={it.to}
              aria-current={it.current ? 'page' : undefined}
              className={it.current ? 'font-medium' : undefined}
            >
              <span className="min-w-0 flex-1 truncate">{it.label}</span>
              {it.current && <Check aria-hidden className="!text-foreground" />}
            </Link>
          </DropdownMenuItem>
        ))}
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

const Separator = ({ className }: { className?: string }) => (
  <ChevronRight aria-hidden className={cn('size-3.5 shrink-0 opacity-50', className)} />
)
