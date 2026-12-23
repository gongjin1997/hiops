import { Search, X } from 'lucide-react'
import * as React from 'react'
import { Input } from '@/components/ui/input'
import { useDebouncedCallback } from '@/hooks/use-debounce'
import { cn } from '@/lib/utils'

/**
 * 搜索框：输入防抖后触发 onSearch，回车立即触发，带清除按钮。
 * value 变化（例如重置筛选）时会同步到输入框。
 */
export function SearchInput({
  value = '',
  onSearch,
  placeholder = '搜索',
  delay = 400,
  className,
  autoFocus,
}: {
  value?: string
  onSearch: (v: string) => void
  placeholder?: string
  delay?: number
  className?: string
  autoFocus?: boolean
}) {
  const [text, setText] = React.useState(value)
  const debounced = useDebouncedCallback(onSearch, delay)

  // 外部值变化（例如点了“清除筛选”）时同步到输入框
  const [prev, setPrev] = React.useState(value)
  if (value !== prev) {
    setPrev(value)
    setText(value)
  }

  return (
    <Input
      value={text}
      autoFocus={autoFocus}
      placeholder={placeholder}
      aria-label={placeholder}
      // 页面上按 / 会聚焦第一个带这个标记的搜索框
      data-page-search=""
      wrapperClassName={cn('w-full sm:w-64', className)}
      leading={<Search />}
      onChange={(e) => {
        setText(e.target.value)
        debounced(e.target.value.trim())
      }}
      onKeyDown={(e) => {
        if (e.key === 'Enter') {
          debounced.cancel()
          onSearch(text.trim())
        }
      }}
      trailing={
        text ? (
          <button
            type="button"
            aria-label="清除"
            className="flex size-6 items-center justify-center rounded text-muted-foreground hover:bg-accent hover:text-foreground"
            onClick={() => {
              setText('')
              debounced.cancel()
              onSearch('')
            }}
          >
            <X className="size-3.5" />
          </button>
        ) : undefined
      }
    />
  )
}
