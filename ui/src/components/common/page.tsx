import { useRouter } from '@tanstack/react-router'
import { ArrowLeft } from 'lucide-react'
import * as React from 'react'
import { Button } from '@/components/ui/button'
import { useDocumentTitle } from '@/hooks/use-document-title'
import { usePageMeta } from '@/stores/page-meta'
import { cn } from '@/lib/utils'

/**
 * 页面容器：统一的边距、铺满方式和顶部操作栏。
 * 页面不显示大标题，位置由顶栏面包屑说明；title 只用作浏览器标签和读屏的页面标题。
 * 按钮不要放在页面上：放进它操作的那块内容（列表工具栏 DataTable actions、卡片标题 Panel actions）。
 * back / extra / actions 仍然可用（会在内容上方出现一行操作栏），只留给确实没有所属卡片的情况。
 * 详情页用 crumb 把面包屑最后一级换成具体名称。
 *
 *   <Page title="主机" fill="screen"><DataTable actions={<Button>新建主机</Button>} ... /></Page>
 *   <Page title={host.name} crumb={host.name}>...</Page>
 */
export function Page({
  title,
  description,
  actions,
  back,
  extra,
  children,
  className,
  width = 'default',
  documentTitle,
  fill = 'min',
  crumb,
  showTitle,
}: {
  title?: React.ReactNode
  description?: React.ReactNode
  actions?: React.ReactNode
  /** 显示返回按钮；传字符串则跳到该路径，传 true 则返回上一页 */
  back?: boolean | string
  /** 标题下方的附加内容（标签、元信息） */
  extra?: React.ReactNode
  children?: React.ReactNode
  className?: string
  /** narrow 适合表单、设置类页面 */
  width?: 'default' | 'narrow' | 'full'
  /** 浏览器标签标题，默认取 title（字符串时） */
  documentTitle?: string
  /**
   * 铺满屏幕：
   * - 'screen'：页面正好一屏高，最后一块（通常是表格）撑满剩余高度，表格在内部滚动。列表页用这个。
   * - 'min'：页面至少一屏高，最后一块撑到屏幕底部，内容多时正常往下滚。
   * 默认 'min'，所有页面高度一致、不会有的页面短一截；传 false 关闭。
   * 只在桌面宽度生效，手机上按内容自然排列。
   */
  fill?: 'screen' | 'min' | false
  /** 面包屑最后一级显示的文字（详情页的名称） */
  crumb?: string
  /** 确实需要页面大标题时打开（例如没有顶栏的独立页面） */
  showTitle?: boolean
}) {
  useDocumentTitle(documentTitle ?? crumb ?? (typeof title === 'string' ? title : undefined))
  const setCrumb = usePageMeta((s) => s.setCrumb)
  React.useEffect(() => {
    setCrumb(crumb)
    return () => setCrumb(undefined)
  }, [crumb, setCrumb])
  const hasBar = showTitle ? !!(title || actions) : !!(back || extra || actions)
  return (
    <div
      className={cn(
        'mx-auto w-full px-4 pb-12 pt-5 md:px-8 md:pt-7',
        width === 'default' && 'max-w-content',
        width === 'narrow' && 'max-w-4xl',
        fill && 'lg:pb-8',
        fill === 'screen' && 'lg:flex lg:h-[calc(100vh-var(--header-height))] lg:flex-col',
        // 只有最小高度时用网格撑满：Chrome 88 里，只有 min-height 的竖向 flex 撑开的子元素
        // 不算确定高度，里面的网格行不会拉伸，卡片会停在内容高度，下面留空。网格行没有这个问题。
        fill === 'min' &&
          (hasBar
            ? 'lg:grid lg:min-h-[calc(100vh-var(--header-height))] lg:grid-rows-[auto_1fr]'
            : 'lg:grid lg:min-h-[calc(100vh-var(--header-height))] lg:grid-rows-[1fr]'),
        className,
      )}
    >
      {showTitle ? (
        (title || actions) && (
          <PageHeader
            title={title}
            description={description}
            actions={actions}
            back={back}
            extra={extra}
          />
        )
      ) : (
        <>
          {title && <h1 className="sr-only">{title}</h1>}
          {(back || extra || actions) && <PageBar back={back} extra={extra} actions={actions} />}
        </>
      )}
      <div
        className={cn(
          // fill="min" 时外层只有最小高度：用 grow（基准 auto）而不是 flex-1（基准 0%），
          // Chrome 88 在只有 min-height 的竖向 flex 里不会把基准 0% 的子元素撑开
          fill === 'min'
            ? 'flex flex-col gap-5 lg:grow lg:[&>*:last-child]:grow'
            : fill
              ? 'flex flex-col gap-5 lg:min-h-0 lg:flex-1 lg:[&>*:last-child]:flex-1'
              : 'space-y-5',
        )}
      >
        {children}
      </div>
    </div>
  )
}

/** 内容上方的紧凑操作栏：返回、元信息（状态、标签）、页面级按钮 */
export function PageBar({
  back,
  extra,
  actions,
  className,
}: {
  back?: boolean | string
  extra?: React.ReactNode
  actions?: React.ReactNode
  className?: string
}) {
  const router = useRouter()
  return (
    <div
      className={cn(
        'mb-4 flex min-h-9 flex-wrap items-center justify-between gap-x-6 gap-y-2',
        className,
      )}
    >
      <div className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1.5 text-13 text-muted-foreground">
        {back && (
          <Button
            variant="ghost"
            size="sm"
            className="-ml-2 text-muted-foreground"
            onClick={() =>
              typeof back === 'string' ? router.navigate({ to: back }) : router.history.back()
            }
          >
            <ArrowLeft />
            返回
          </Button>
        )}
        {back && extra && <span className="h-3.5 w-px bg-border" aria-hidden />}
        {extra}
      </div>
      {actions && <div className="ml-auto flex flex-wrap items-center gap-2">{actions}</div>}
    </div>
  )
}

export function PageHeader({
  title,
  description,
  actions,
  back,
  extra,
  className,
}: {
  title?: React.ReactNode
  description?: React.ReactNode
  actions?: React.ReactNode
  back?: boolean | string
  extra?: React.ReactNode
  className?: string
}) {
  const router = useRouter()
  return (
    <div
      className={cn('mb-6 flex flex-wrap items-start justify-between gap-x-6 gap-y-3', className)}
    >
      <div className="flex min-w-0 items-start gap-2">
        {back && (
          <Button
            variant="ghost"
            size="icon-sm"
            className="-ml-1.5 mt-px text-muted-foreground"
            aria-label="返回"
            onClick={() =>
              typeof back === 'string' ? router.navigate({ to: back }) : router.history.back()
            }
          >
            <ArrowLeft />
          </Button>
        )}
        <div className="min-w-0 space-y-1">
          {title && (
            <h1 className="truncate font-display text-xl font-semibold tracking-[-0.01em]">
              {title}
            </h1>
          )}
          {description && (
            <p className="max-w-[70ch] text-13 text-muted-foreground">{description}</p>
          )}
          {extra && (
            <div className="flex flex-wrap items-center gap-x-3 gap-y-1.5 pt-1.5 text-13 text-muted-foreground">
              {extra}
            </div>
          )}
        </div>
      </div>
      {actions && <div className="flex flex-wrap items-center gap-2">{actions}</div>}
    </div>
  )
}

/**
 * 长表单的操作栏：放在表单卡片的最后，滚动时吸在屏幕底部，和卡片连成一体（不是另一张浮起来的卡片）。
 *   <Card className="overflow-visible"> …表单分区… <StickyFooter>…按钮…</StickyFooter></Card>
 */
export function StickyFooter({
  children,
  className,
  start,
}: {
  children: React.ReactNode
  className?: string
  start?: React.ReactNode
}) {
  return (
    <div
      className={cn(
        'sticky bottom-0 z-10 rounded-b-xl border-t bg-card px-5 py-3 shadow-[0_-10px_20px_-18px_rgba(40,30,20,0.35)] dark:shadow-[0_-10px_20px_-16px_rgba(0,0,0,0.6)] md:px-7',
        className,
      )}
    >
      <div className="flex items-center justify-end gap-2">
        {start && (
          <div className="mr-auto min-w-0 truncate text-13 text-muted-foreground">{start}</div>
        )}
        {children}
      </div>
    </div>
  )
}
