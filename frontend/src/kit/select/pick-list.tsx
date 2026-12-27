import type * as React from 'react'
import { Button } from '@/components/ui/button'
import { msg } from '@/i18n'
import { Notice } from '../feedback/notice'

export interface PickItem {
  key: string
  title: React.ReactNode
  /** 名称下面的说明，每项一行（编号、大小、校验值、不可选原因） */
  meta?: React.ReactNode[]
  disabled?: boolean
}

export interface PickListProps {
  label: string
  items: PickItem[]
  selected?: string
  /** 正在核对的项 */
  pending?: string
  onPick: (key: string) => void
  loading?: boolean
  error?: React.ReactNode
  onRetry?: () => void
  /** 读完了且一项都没有时的说明 */
  empty?: React.ReactNode
  /** 还有下一页时给 */
  onMore?: () => void
  loadingMore?: boolean
  /** 列表正在刷新：暂不允许点选，防止选中马上被替换的旧项 */
  busy?: boolean
}

/** 在表单里直接列出一批文件或对象，逐项点“选择”。要看编号、大小、校验值才能决定时用它。 */
export function PickList({
  label,
  items,
  selected,
  pending,
  onPick,
  loading,
  error,
  onRetry,
  empty,
  onMore,
  loadingMore,
  busy,
}: PickListProps) {
  const S = msg.common.select
  const note = 'px-3 py-2.5 text-13 text-muted-foreground'
  let body: React.ReactNode
  if (loading)
    body = (
      <p role="status" className={note}>
        {msg.common.loading}
      </p>
    )
  else if (error)
    body = (
      <Notice
        type="error"
        action={
          onRetry && (
            <Button variant="outline" size="sm" onClick={onRetry}>
              {msg.common.retry}
            </Button>
          )
        }
      >
        {error}
      </Notice>
    )
  else if (!items.length && !onMore) body = <p className={note}>{empty ?? msg.common.noOptions}</p>
  else
    body = items.map((item) => {
      const on = item.key === selected
      return (
        <div
          role="listitem"
          key={item.key}
          className="flex items-start gap-3 border-b px-3 py-2.5 last:border-b-0"
        >
          <div className="min-w-0 flex-1 text-sm">
            <span className="break-words">{item.title}</span>
            {item.meta?.map((line, i) => (
              <div key={i} className="break-words text-13 text-muted-foreground">
                {line}
              </div>
            ))}
          </div>
          <Button
            size="xs"
            variant={on ? 'default' : 'outline'}
            aria-pressed={on}
            disabled={busy || item.disabled}
            loading={pending === item.key}
            onClick={() => onPick(item.key)}
          >
            {on ? S.chosen : S.pick}
          </Button>
        </div>
      )
    })
  return (
    <div
      role="list"
      aria-label={label}
      aria-busy={loading || loadingMore || undefined}
      className="max-h-80 overflow-auto rounded-lg border"
    >
      {body}
      {!loading && !error && onMore && (
        <div className="p-2 text-center">
          <Button variant="quiet" size="sm" loading={loadingMore} onClick={onMore}>
            {S.more}
          </Button>
        </div>
      )}
    </div>
  )
}
