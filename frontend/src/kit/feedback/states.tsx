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
import { Button, ButtonSizeContext } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/misc'
import { msg } from '@/i18n'
import { isApiError } from '@/lib/request/errors'
import { cn } from '@/lib/utils'
import { PaneSection, Panel, SplitPanel } from '../layout/panel'
import { errorContent, renderErrorText } from './request-error'

/*
 * 空、没搜到、出错、没权限、整页状态。任何时候都不留白页；空状态不拿来报错。
 */

interface BlockProps {
  icon?: React.ReactNode
  /** 图标圆的颜色：出错偏红，没权限偏黄，其余是燕麦色 */
  tone?: 'error' | 'warning'
  title: React.ReactNode
  description?: React.ReactNode
  action?: React.ReactNode
  /** 出错时是 alert，其余是 status */
  role?: 'status' | 'alert'
  /** 图表这类高度固定的小区域：不要图标、少留白 */
  compact?: boolean
  className?: string
}

const stateSpot = {
  plain: 'bg-area text-foreground/70',
  error: 'bg-destructive-soft text-destructive',
  warning: 'bg-warning-soft text-warning',
}

/** 一块区域的状态：图标、标题、一行说明、下一步。在所在区域里居中。 */
export function BlockState({
  icon,
  tone,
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
        <span
          className={cn(
            'mb-2 flex size-11 items-center justify-center rounded-full [&_svg]:size-5',
            stateSpot[tone ?? 'plain'],
          )}
        >
          {icon ?? <Inbox aria-hidden />}
        </span>
      )}
      <div className="text-sm font-medium">{title}</div>
      {description && (
        <div className="max-w-md break-words text-13 text-muted-foreground [text-wrap:balance]">
          {description}
        </div>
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
export function EmptyState(props: Omit<BlockProps, 'icon' | 'role' | 'tone'>) {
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
  description,
  actions,
  compact,
}: {
  error: unknown
  onRetry?: () => void
  title?: React.ReactNode
  /** 代替接口给的原因 */
  description?: React.ReactNode
  /** 重试左边的其他出路 */
  actions?: React.ReactNode
  compact?: boolean
}) {
  if (isApiError(error) && error.status === 403)
    return (
      <ForbiddenState
        description={description ?? error.message}
        action={actions}
        compact={compact}
      />
    )
  return (
    <BlockState
      role="alert"
      tone="error"
      compact={compact}
      icon={<CircleAlert aria-hidden />}
      title={title ?? msg.common.errors.readFailed}
      description={description ?? errorContent(error)}
      action={
        (actions || onRetry) && (
          <>
            {actions}
            {onRetry && (
              <Button variant="outline" onClick={onRetry}>
                <RotateCw aria-hidden />
                {msg.common.retry}
              </Button>
            )}
          </>
        )
      }
    />
  )
}

/** 没有权限：需要什么权限、找谁开通。 */
export function ForbiddenState({
  description,
  action,
  compact,
}: {
  description?: React.ReactNode
  action?: React.ReactNode
  compact?: boolean
}) {
  return (
    <BlockState
      tone="warning"
      compact={compact}
      icon={<Lock aria-hidden />}
      title={msg.shell.states.forbiddenBlockTitle}
      description={description ?? msg.shell.states.forbiddenPageBody}
      action={action}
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

/** 整页加载：页面还没有任何内容时用。split：左栏加正文的详情页。 */
export function PageLoading({ split }: { split?: boolean }) {
  if (split)
    return (
      <SplitPanel
        side={
          <PaneSection>
            <Loading />
          </PaneSection>
        }
      >
        <PaneSection>
          <Loading rows={8} />
        </PaneSection>
      </SplitPanel>
    )
  return (
    <Panel>
      <Loading rows={8} />
    </Panel>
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
        <span
          className={cn(
            'mb-4 flex size-14 items-center justify-center rounded-full [&_svg]:size-6',
            stateSpot[
              kind === 'crash' || kind === 'error'
                ? 'error'
                : kind === 'forbidden'
                  ? 'warning'
                  : 'plain'
            ],
          )}
        >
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
