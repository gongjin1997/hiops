import {
  CircleAlert,
  FileQuestion,
  Inbox,
  Lock,
  RotateCw,
  SearchX,
  ServerCrash,
  Unplug,
} from 'lucide-react'
import * as React from 'react'
import { PixelLoader } from '@/components/common/pixel-mark'
import { Button, ButtonSizeContext } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/misc'
import { msg } from '@/i18n'
import { isApiError } from '@/lib/request/errors'
import { cn } from '@/lib/utils'
import { Panel } from '../layout/panel'
import { internalError, renderErrorText } from './request-error'

/*
 * 空、没搜到、出错、没权限、整页状态。任何时候都不留白页；空状态不拿来报错。
 */

interface BlockProps {
  icon?: React.ReactNode
  title: React.ReactNode
  description?: React.ReactNode
  action?: React.ReactNode
  /** 出错时是 alert，其余是 status */
  role?: 'status' | 'alert'
  /** 图表这类高度固定的小区域：不要图标、少留白 */
  compact?: boolean
  className?: string
}

/** 一块区域的状态：图标、标题、一行说明、下一步。在所在区域里居中。 */
export function BlockState({
  icon,
  title,
  description,
  action,
  role = 'status',
  compact,
  className,
}: BlockProps) {
  return (
    <div
      role={role}
      data-block-state=""
      className={cn(
        'flex w-full flex-col items-center justify-center px-6 text-center',
        compact ? 'gap-1 py-4' : 'min-h-full gap-1.5 py-12',
        className,
      )}
    >
      {!compact && (
        <span className="mb-2 flex size-11 items-center justify-center rounded-full bg-muted text-muted-foreground [&_svg]:size-5">
          {icon ?? <Inbox aria-hidden />}
        </span>
      )}
      <div className="text-sm font-medium">{title}</div>
      {description && (
        <div className="max-w-md break-words text-13 text-muted-foreground">{description}</div>
      )}
      {action && (
        <div className="mt-3 flex flex-wrap items-center justify-center gap-2">
          <ButtonSizeContext.Provider value={compact ? 'sm' : undefined}>
            {action}
          </ButtonSizeContext.Provider>
        </div>
      )}
    </div>
  )
}

/** 还没有数据：说明现在没有什么、下一步做什么。 */
export function EmptyState(props: Omit<BlockProps, 'icon' | 'role'>) {
  return <BlockState {...props} />
}

/** 筛选没有结果：给“清除筛选”。 */
export function NoMatchState({ title, onClear }: { title: React.ReactNode; onClear?: () => void }) {
  return (
    <BlockState
      icon={<SearchX aria-hidden />}
      title={title}
      action={
        onClear && (
          <Button variant="outline" onClick={onClear}>
            {msg.common.clearFilters}
          </Button>
        )
      }
    />
  )
}

/** 读取失败：原因加“重试”；没权限时换成没权限的说明。 */
export function ErrorState({
  error,
  onRetry,
  title,
  compact,
}: {
  error: unknown
  onRetry?: () => void
  title?: React.ReactNode
  compact?: boolean
}) {
  let desc: React.ReactNode = msg.common.errors.network
  if (isApiError(error)) {
    if (error.status === 403)
      return <ForbiddenState description={error.message} compact={compact} />
    const failure = internalError(error)
    desc =
      failure?.content ??
      failure?.text ??
      (error.status >= 500 && !error.message
        ? msg.common.errors.serviceUnavailable(error.status)
        : error.message)
  } else if (error instanceof Error && error.message) {
    desc = error.message
  }
  return (
    <BlockState
      role="alert"
      compact={compact}
      icon={<CircleAlert aria-hidden />}
      title={title ?? msg.common.errors.readFailed}
      description={desc}
      action={
        onRetry && (
          <Button variant="outline" onClick={onRetry}>
            <RotateCw aria-hidden />
            {msg.common.retry}
          </Button>
        )
      }
    />
  )
}

/** 没有权限：需要什么权限、找谁开通。 */
export function ForbiddenState({
  description,
  compact,
}: {
  description?: React.ReactNode
  compact?: boolean
}) {
  return (
    <BlockState
      compact={compact}
      icon={<Lock aria-hidden />}
      title={msg.shell.states.forbiddenBlockTitle}
      description={description ?? msg.shell.states.forbiddenPageBody}
    />
  )
}

export type PageStateKind =
  'forbidden' | 'notFound' | 'envGone' | 'noEnv' | 'crash' | 'objectGone' | 'error'

const pageIcon: Record<PageStateKind, React.ReactNode> = {
  forbidden: <Lock aria-hidden />,
  notFound: <FileQuestion aria-hidden />,
  envGone: <Unplug aria-hidden />,
  noEnv: <Unplug aria-hidden />,
  crash: <ServerCrash aria-hidden />,
  objectGone: <FileQuestion aria-hidden />,
  error: <CircleAlert aria-hidden />,
}

/** 骨架：内容还没回来时占住位置。rows 是行数。 */
export function Loading({
  rows = 4,
  title = true,
  className,
  label,
}: {
  rows?: number
  title?: boolean
  className?: string
  label?: string
}) {
  return (
    <div
      role="status"
      aria-busy="true"
      aria-label={label ?? msg.common.loading}
      data-skeleton=""
      className={cn('space-y-3', className)}
    >
      {title && <Skeleton className="h-4 w-1/3" />}
      {Array.from({ length: rows }, (_, i) => (
        <Skeleton key={i} className="h-3.5" style={{ width: `${96 - ((i * 17) % 43)}%` }} />
      ))}
    </div>
  )
}

/** 整页加载：页面还没有任何内容时用。 */
export function PageLoading({ rows = 8 }: { rows?: number }) {
  return (
    <Panel>
      <Loading rows={rows} />
    </Panel>
  )
}

/** 切换页面时代码还没下载完：和启动画面同一个动画，300 毫秒后才出现，快的时候不闪。 */
export function RouteLoading() {
  const [shown, setShown] = React.useState(false)
  React.useEffect(() => {
    const t = window.setTimeout(() => setShown(true), 300)
    return () => window.clearTimeout(t)
  }, [])
  return (
    <div
      role="status"
      aria-label={msg.common.loading}
      className="flex flex-1 items-center justify-center"
    >
      {shown && <PixelLoader />}
    </div>
  )
}

/** 整页状态：内容区里没有任何可用内容时用。 */
export function PageState({
  kind,
  title,
  description,
  actions,
  code,
}: {
  kind: PageStateKind
  title?: React.ReactNode
  description?: React.ReactNode
  actions?: React.ReactNode
  code?: string
}) {
  const S = msg.shell.states
  const defaults: Record<PageStateKind, [React.ReactNode, React.ReactNode]> = {
    forbidden: [S.forbiddenPageTitle, S.forbiddenPageBody],
    notFound: [S.notFoundTitle, S.notFoundBody],
    envGone: [S.envGoneTitle, S.envGoneBody],
    noEnv: [S.noEnvTitle, S.noEnvBody],
    crash: [S.crashTitle, S.crashBody],
    objectGone: [S.notFoundTitle, null],
    error: [S.loadFailedTitle, null],
  }
  const [t, d] = defaults[kind]
  const body = description ?? d
  return (
    <Panel>
      <div
        role={kind === 'crash' || kind === 'error' ? 'alert' : 'status'}
        data-page-state={kind}
        className="flex min-h-full flex-col items-center justify-center px-6 py-16 text-center"
      >
        <span className="mb-4 flex size-14 items-center justify-center rounded-full bg-muted text-muted-foreground [&_svg]:size-6">
          {pageIcon[kind]}
        </span>
        <div className="text-lg font-semibold">{title ?? t}</div>
        {body && (
          <div className="mt-1.5 max-w-lg break-words text-sm text-muted-foreground">
            {kind === 'error' ? renderErrorText(body) : body}
          </div>
        )}
        {code && (
          <code className="mt-2 break-all font-mono text-code text-muted-foreground">{code}</code>
        )}
        {actions && (
          <div className="mt-6 flex flex-wrap items-center justify-center gap-2">{actions}</div>
        )}
      </div>
    </Panel>
  )
}
