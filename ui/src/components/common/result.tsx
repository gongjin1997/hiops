import { Link } from '@tanstack/react-router'
import { CheckCircle2, Clock, XCircle } from 'lucide-react'
import * as React from 'react'
import { Button } from '@/components/ui/button'
import { cn } from '@/lib/utils'

const presets = {
  403: {
    code: '403',
    title: '没有访问权限',
    description: '你的账号没有这个页面的权限。如果需要，请联系管理员开通。',
  },
  404: { code: '404', title: '页面不存在', description: '地址可能输错了，或者页面已经被移走。' },
  500: {
    code: '500',
    title: '页面出错了',
    description: '加载这个页面时发生了错误，可以刷新重试。',
  },
}

const icons = {
  success: { icon: CheckCircle2, color: 'text-success', title: '提交成功' },
  error: { icon: XCircle, color: 'text-destructive', title: '提交失败' },
  pending: { icon: Clock, color: 'text-warning', title: '正在处理' },
}

type Status = keyof typeof presets | keyof typeof icons

/**
 * 结果页：403 / 404 / 500 用大号数字，success / error / pending 用图标，也可以只给自定义标题。
 * 默认在所在区域里上下居中；整页使用时外层给足高度即可（例如 min-h-[calc(100vh-var(--header-height))]）。
 */
export function Result({
  status,
  title,
  description,
  extra,
  icon,
  children,
  className,
}: {
  status?: Status
  title?: React.ReactNode
  description?: React.ReactNode
  extra?: React.ReactNode
  /** 自定义图标，替代预设的数字或图标 */
  icon?: React.ReactNode
  /** 说明下面的补充内容，比如单据摘要、失败原因列表 */
  children?: React.ReactNode
  className?: string
}) {
  const p = status && status in presets ? presets[status as keyof typeof presets] : undefined
  const ic = status && status in icons ? icons[status as keyof typeof icons] : undefined
  return (
    <div
      className={cn(
        'flex h-full min-h-[50vh] flex-1 flex-col items-center justify-center px-6 py-12 text-center',
        className,
      )}
    >
      {icon}
      {!icon && p && (
        <div className="text-6xl font-semibold tabular-nums tracking-tight text-foreground/20">
          {p.code}
        </div>
      )}
      {!icon && ic && <ic.icon aria-hidden className={cn('size-12', ic.color)} strokeWidth={1.5} />}
      <h1 className="mt-4 text-lg font-semibold">{title ?? p?.title ?? ic?.title}</h1>
      {(description ?? p?.description) && (
        <p className="mt-2 max-w-md text-sm leading-6 text-muted-foreground">
          {description ?? p?.description}
        </p>
      )}
      {children && <div className="mt-6 w-full max-w-md text-left">{children}</div>}
      <div className="mt-6 flex flex-wrap justify-center gap-2">
        {extra ?? (
          <Button asChild variant="outline">
            <Link to="/">回到首页</Link>
          </Button>
        )}
      </div>
    </div>
  )
}
