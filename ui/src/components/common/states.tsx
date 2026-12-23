import { AlertCircle, ArrowLeft, FileQuestion, Inbox, Lock, RefreshCw, SearchX } from 'lucide-react'
import * as React from 'react'
import { Button } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/misc'
import { errorMessage, isApiError } from '@/lib/http/types'
import { LogoMark } from './brand'
import { cn } from '@/lib/utils'

/** 空状态 */
export function EmptyState({
  title = '暂无数据',
  description,
  icon,
  action,
  className,
  size = 'default',
}: {
  title?: React.ReactNode
  description?: React.ReactNode
  icon?: React.ReactNode
  action?: React.ReactNode
  className?: string
  size?: 'sm' | 'default'
}) {
  return (
    <div
      className={cn(
        'flex flex-col items-center justify-center text-center',
        size === 'sm' ? 'gap-1.5 py-8' : 'gap-2 py-14',
        className,
      )}
    >
      <div
        className={cn(
          'flex items-center justify-center rounded-full bg-muted text-muted-foreground',
          size === 'sm' ? 'size-9 [&_svg]:size-4' : 'size-12 [&_svg]:size-5',
        )}
      >
        {icon ?? <Inbox />}
      </div>
      <div className="mt-1 text-sm font-medium">{title}</div>
      {description && <div className="max-w-sm text-sm text-muted-foreground">{description}</div>}
      {action && <div className="mt-2">{action}</div>}
    </div>
  )
}

/** 搜索无结果 */
export function NoResults({ onReset }: { onReset?: () => void }) {
  return (
    <EmptyState
      icon={<SearchX />}
      title="没有符合条件的数据"
      description="换个关键字，或者清除筛选条件再试试。"
      action={
        onReset && (
          <Button variant="outline" size="sm" onClick={onReset}>
            清除筛选
          </Button>
        )
      }
    />
  )
}

/** 加载失败 */
export function ErrorState({
  error,
  title,
  onRetry,
  back,
  className,
}: {
  error?: unknown
  title?: React.ReactNode
  onRetry?: () => void
  /** 找不到或没权限时给一个返回的去处，例如 { label: '返回主机列表', onClick } */
  back?: { label: string; onClick: () => void }
  className?: string
}) {
  // 找不到、没权限时重试没有用，换成返回；文字也说清楚是哪种情况
  const notFound = isApiError(error) && error.isNotFound
  const forbidden = isApiError(error) && error.isForbidden
  const backBtn = back && (
    <Button variant="outline" size="sm" onClick={back.onClick}>
      <ArrowLeft />
      {back.label}
    </Button>
  )
  if (notFound || forbidden)
    return (
      <EmptyState
        className={className}
        icon={notFound ? <FileQuestion /> : <Lock />}
        title={title ?? (notFound ? '找不到这条数据' : '没有权限查看')}
        description={notFound ? '可能已经被删除，或者链接有误。' : '需要的话请联系管理员开通权限。'}
        action={backBtn}
      />
    )
  return (
    <EmptyState
      className={className}
      icon={<AlertCircle className="text-destructive" />}
      title={title ?? '加载失败'}
      description={error ? errorMessage(error) : undefined}
      action={
        (onRetry || backBtn) && (
          <div className="flex items-center gap-2">
            {backBtn}
            {onRetry && (
              <Button variant="outline" size="sm" onClick={onRetry}>
                <RefreshCw />
                重试
              </Button>
            )}
          </div>
        )
      }
    />
  )
}

/** 统一处理 query 的三种状态：加载中 / 出错 / 有数据 */
export function QueryBoundary<T>({
  query,
  children,
  loading,
  empty,
  isEmpty,
}: {
  query: {
    data: T | undefined
    isPending: boolean
    isError: boolean
    error: unknown
    refetch: () => unknown
  }
  children: (data: T) => React.ReactNode
  loading?: React.ReactNode
  empty?: React.ReactNode
  isEmpty?: (data: T) => boolean
}) {
  if (query.isPending) return <>{loading ?? <BlockSkeleton />}</>
  if (query.isError || query.data === undefined)
    return <ErrorState error={query.error} onRetry={() => query.refetch()} />
  if (isEmpty?.(query.data)) return <>{empty ?? <EmptyState />}</>
  return <>{children(query.data)}</>
}

export function BlockSkeleton({ rows = 4, className }: { rows?: number; className?: string }) {
  return (
    <div className={cn('space-y-3', className)}>
      <Skeleton className="h-5 w-1/3" />
      {Array.from({ length: rows }).map((_, i) => (
        <Skeleton key={i} className="h-4" style={{ width: `${90 - i * 12}%` }} />
      ))}
    </div>
  )
}

/**
 * 整页加载（切换页面时数据还没回来）。和首次打开时的等待画面一样；
 * 在内容区正中，高度占满内容区，出现和消失时布局不跳。
 * 只有加载超过 300ms 才会出现（router 的 defaultPendingMs），出现后至少停留 500ms，不会一闪而过。
 * 表格和卡片里的局部加载仍然用骨架屏，按钮用小转圈。
 */
export function PageLoading({ label = '正在加载' }: { label?: string }) {
  return (
    <div
      role="status"
      className="flex min-h-[calc(100vh-var(--header-height))] flex-col items-center justify-center gap-3"
    >
      <LogoMark size={32} className="motion-safe:animate-pulse" />
      <span className="text-13 text-muted-foreground">{label}</span>
    </div>
  )
}
