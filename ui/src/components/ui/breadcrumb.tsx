import { Link } from '@tanstack/react-router'
import { Check, ChevronDown, ChevronRight } from 'lucide-react'
import { Fragment, type ReactNode } from 'react'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { cn } from '@/lib/utils'

export interface BreadcrumbMenuItem {
  title: string
  to: string
  icon?: ReactNode
  /** 当前所在的页面（打勾） */
  current?: boolean
}

export interface BreadcrumbItem {
  title: string
  /** 可以点：跳到这一级（例如详情页上的“主机”回到列表） */
  to?: string
  /** 可以展开：点开一个小菜单，跳到这一级下面的页面（例如“资产”下的主机、申请主机） */
  menu?: BreadcrumbMenuItem[]
}

/** 每一级都是同样大小的点击区域，悬停时有浅底，和侧栏的悬停一致 */
const levelBase =
  'inline-flex h-7 min-w-0 items-center gap-1 rounded-md px-1.5 transition-colors hover:bg-shell-accent hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/40'

function LevelMenu({ item, className }: { item: BreadcrumbItem; className?: string }) {
  return (
    <DropdownMenu>
      <DropdownMenuTrigger
        className={cn(
          levelBase,
          'data-[state=open]:bg-shell-accent data-[state=open]:text-foreground',
          className,
        )}
      >
        <span className="truncate">{item.title}</span>
        <ChevronDown className="size-3 shrink-0 opacity-60" aria-hidden />
      </DropdownMenuTrigger>
      <DropdownMenuContent align="start" className="min-w-44">
        {item.menu!.map((m) => (
          <DropdownMenuItem key={m.to} asChild>
            <Link
              to={m.to}
              aria-current={m.current ? 'page' : undefined}
              className={cn(m.current && 'font-medium text-foreground')}
            >
              {m.icon}
              <span className="flex-1 truncate">{m.title}</span>
              {m.current && <Check className="!size-3.5" aria-label="当前页面" />}
            </Link>
          </DropdownMenuItem>
        ))}
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

/**
 * 面包屑：告诉你在哪儿，也能当菜单用。
 * - 有 menu 的一级（菜单分组）点开是它下面的页面，可以直接跳过去；
 * - 有 to 的一级（例如详情页上的列表页）点了回去；
 * - 最后一级是当前页面，只显示。
 * 手机上只留最后两级。
 */
export function Breadcrumb({ items, className }: { items: BreadcrumbItem[]; className?: string }) {
  if (items.length === 0) return null
  return (
    <nav
      aria-label="面包屑"
      className={cn(
        '-ml-1.5 flex min-w-0 items-center gap-0.5 text-13 text-muted-foreground',
        className,
      )}
    >
      {items.map((item, i) => {
        const n = items.length
        const last = i === n - 1
        // 手机上只留最后两级：上一级尽量完整显示（收缩得比当前这一级慢），放不下时两级都省略。
        // 每一级都缩成“交…”“部署…”什么也看不出来，不如直接不显示更上面的层级
        const hideOnPhone = i < n - 2
        const parent = i === n - 2
        const responsive = cn(hideOnPhone && 'max-md:hidden', parent && 'max-md:[flex-shrink:0.3]')
        return (
          <Fragment key={`${item.title}-${i}`}>
            {i > 0 && (
              <ChevronRight
                aria-hidden
                className={cn('size-3.5 shrink-0 opacity-50', i <= n - 2 && 'max-md:hidden')}
              />
            )}
            {item.menu?.length ? (
              <LevelMenu item={item} className={responsive} />
            ) : item.to && !last ? (
              <Link to={item.to} className={cn(levelBase, 'truncate', responsive)}>
                {item.title}
              </Link>
            ) : (
              <span
                aria-current={last ? 'page' : undefined}
                className={cn('truncate px-1.5', last && 'text-foreground/80', responsive)}
              >
                {item.title}
              </span>
            )}
          </Fragment>
        )
      })}
    </nav>
  )
}
