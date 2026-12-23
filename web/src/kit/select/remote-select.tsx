import { useInfiniteQuery, useQueryClient } from '@tanstack/react-query'
import * as React from 'react'
import { type ReactNode, useEffect, useRef, useState } from 'react'
import { Button } from '@/components/ui/button'
import { msg } from '@/i18n'
import { isApiError } from '@/lib/request/errors'
import { CopyText } from '../display/text'
import { type Option, Select } from './select'

/*
 * 远程下拉：从服务端分页搜索的对象里选。全站只有这一种。
 * 候选接口统一是 ?q=&limit=&cursor= → { items: [{ id, name, description, disabled, disabledReason }], nextCursor }。
 * 每次打开从第一页读；停止输入 200 毫秒后搜索，期间不显示旧结果，选不到旧列表里的项。
 * 不自动选中第一项：回车只选用户用方向键挑中的那项。滚到底、按 PageDown 或点“加载更多”读下一页。
 * 底部一行写状态：读取失败可重试（带请求编号）、翻页失效可从头读取、已显示全部、没有匹配可清除搜索。
 * 不可选的候选照常列出并写原因。选项不多（几十个以内、一次读完）的用 Select。
 */

export interface CandidateLike {
  id: string
  name?: string
  description?: string
  disabled?: boolean
  disabledReason?: string
}

export interface CandidatePage<C> {
  items: C[]
  nextCursor?: string
}

interface BaseProps<C extends CandidateLike> {
  /** 查询键前缀（环境、对象类型）；搜索词由组件补上 */
  queryKey: readonly unknown[]
  /** 读一页候选 */
  fetchPage: (q: string, cursor: string, signal: AbortSignal) => Promise<CandidatePage<C>>
  /** 候选的显示名：默认是名称；名称和 id 不同且需要区分时写“名称 (id)” */
  itemLabel?: (item: C) => string
  /** 在接口之外再加的限制：返回不可选的原因 */
  itemDisabled?: (item: C) => string | undefined
  /** 已选值的显示名（编辑时的初始值，候选还没读到） */
  labels?: Record<string, string>
  placeholder?: string
  disabled?: boolean
  clearable?: boolean
  /** 没有任何候选时，下拉里的提示（如去哪里登记、找谁开通） */
  emptyHint?: ReactNode
  /** 用对象的叫法改写状态文字：“未找到匹配的账号”“无法读取执行账号，请重试”“刷新连接” */
  texts?: {
    noMatch?: ReactNode
    failed?: ReactNode
    refresh?: ReactNode
    expired?: ReactNode
    restart?: ReactNode
  }
  /** 不能读取候选的说明（如没有权限、上下文还没就绪）：设了就不发请求，下拉里只显示这句 */
  blockedText?: ReactNode
  /** 页面已经读到的第一页（无搜索词）：第一次打开直接显示，不再请求；搜索过或关上后照常从服务端读 */
  initialPage?: CandidatePage<C>
  /** 页面在用已选值做别的事（如核对、生成）：输入框显示加载中 */
  loading?: boolean
  /** 读取被拒时的说明；返回 undefined 按普通读取失败处理。默认 403 写“没有查看这些选项的权限” */
  deniedText?: (error: unknown) => ReactNode | undefined
  /** 每读到一批候选或读取出错后调用：页面据此核对已选值是否还可用 */
  onLoad?: (state: { items: C[]; error: unknown }) => void
  id?: string
  'aria-label'?: string
  'aria-invalid'?: boolean
  'aria-describedby'?: string
  'aria-required'?: boolean
  'aria-labelledby'?: string
  /** 默认占满所在的表单列 */
  width?: number | '100%'
}

export interface RemoteSelectSingleProps<C extends CandidateLike> extends BaseProps<C> {
  multiple?: false
  value?: string
  onChange?: (value: string | undefined, item?: C) => void
}

export interface RemoteSelectMultipleProps<C extends CandidateLike> extends BaseProps<C> {
  multiple: true
  value?: string[]
  onChange?: (value: string[], items: C[]) => void
}

export type RemoteSelectProps<C extends CandidateLike> =
  RemoteSelectSingleProps<C> | RemoteSelectMultipleProps<C>

/** 把搜索词在文字里加粗。 */
function highlight(text: string, q: string): ReactNode {
  const at = q ? text.toLowerCase().indexOf(q.toLowerCase()) : -1
  if (at < 0) return text
  return (
    <>
      {text.slice(0, at)}
      <strong>{text.slice(at, at + q.length)}</strong>
      {text.slice(at + q.length)}
    </>
  )
}

/** 出错时可以报给管理员的请求编号（只认安全的字符）。 */
function requestIdOf(error: unknown): string | undefined {
  if (!isApiError(error)) return undefined
  const id = error.details.requestId ?? error.body.requestId
  return typeof id === 'string' && /^[\w-]{1,80}$/.test(id) ? id : undefined
}

const defaultDenied = (error: unknown) =>
  isApiError(error) && error.status === 403 ? msg.common.select.forbidden : undefined

export function RemoteSelect<C extends CandidateLike>(props: RemoteSelectProps<C>) {
  const {
    queryKey,
    fetchPage,
    itemLabel = (c: C) => c.name || c.id,
    itemDisabled,
    labels,
    placeholder,
    disabled,
    clearable = true,
    emptyHint,
    deniedText = defaultDenied,
    onLoad,
    texts,
    blockedText,
    initialPage,
    loading: busy,
    id,
    width = '100%',
  } = props
  const client = useQueryClient()
  const [open, setOpen] = useState(false)
  const [search, setSearch] = useState('')
  const [q, setQ] = useState('')
  const term = search.trim()
  useEffect(() => {
    const t = window.setTimeout(() => setQ(term), 200)
    return () => window.clearTimeout(t)
  }, [term])
  // 读到过的候选：已选值的显示名、onChange 回传的对象都从这里取
  const seen = useRef(new Map<string, C>())
  // 页面给的首页只在第一次打开、还没搜索时用
  const [pristine, setPristine] = useState(!!initialPage)
  useEffect(() => {
    if (term) setPristine(false)
  }, [term])
  // 下拉的开关由这里控制（open 受控）：组件库关下拉是异步的，选中或被禁用时不一定回调 onOpenChange，
  // 这两种情况自己关上，否则候选列表一直挂着，禁用结束后还会再读一遍
  const close = () => {
    setOpen(false)
    setPristine(false)
    setSearch('')
    setQ('')
  }
  useEffect(() => {
    if (disabled) close()
  }, [disabled])

  // 关上或搜索词还在防抖时，键是 null：旧列表立即丢弃（gcTime 0），下次打开从第一页读
  const enabled = open && !disabled && !blockedText && q === term
  const key = [...queryKey, 'candidates', enabled ? q : null]
  const seed =
    pristine && initialPage && !q ? { pages: [initialPage], pageParams: [''] } : undefined
  const list = useInfiniteQuery({
    queryKey: key,
    enabled,
    initialData: seed,
    staleTime: seed ? Infinity : 0,
    gcTime: 0,
    retry: false,
    initialPageParam: '',
    queryFn: ({ pageParam, signal }) => fetchPage(q, pageParam, signal),
    getNextPageParam: (page, _pages, _cursor, used) =>
      page.nextCursor && !used.includes(page.nextCursor) ? page.nextCursor : undefined,
  })

  const denied = list.isError ? deniedText(list.error) : undefined
  // 翻页失效：游标过期（服务端 400），或服务端又给回用过的游标（再翻就是死循环）。只能从头读
  const last = list.data?.pages.at(-1)
  const looped =
    !!last?.nextCursor && (list.data?.pageParams as unknown[]).includes(last.nextCursor)
  const expired =
    looped || (list.isFetchNextPageError && isApiError(list.error) && list.error.status === 400)
  const broken = list.isError || looped
  const loading = !enabled || list.isPending || list.isRefetching

  const items = new Map<string, C>()
  if (!denied && !loading && !expired) {
    for (const page of list.data?.pages ?? []) {
      for (const item of page.items) {
        if (!item.id?.trim()) continue
        const reason = itemDisabled?.(item)
        const merged = reason ? { ...item, disabled: true, disabledReason: reason } : item
        items.set(item.id, merged)
        seen.current.set(item.id, merged)
      }
    }
  }
  const loaded = [...items.values()]
  const options = loaded.map((item) => ({
    value: item.id,
    label: itemLabel(item),
    disabled: !!item.disabled,
    description: item.disabled
      ? item.disabledReason || msg.common.select.unavailable
      : item.description,
  }))

  // 页面核对已选值：每批候选或错误变化时通知一次
  const loadKey = JSON.stringify([
    loaded.map((c) => [c.id, !!c.disabled]),
    list.isError ? String(list.error) : '',
  ])
  const onLoadRef = useRef(onLoad)
  onLoadRef.current = onLoad
  useEffect(() => {
    if (enabled && (list.isSuccess || list.isError))
      onLoadRef.current?.({ items: loaded, error: list.isError ? list.error : undefined })
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [loadKey, enabled])

  const more = () => {
    if (list.hasNextPage && !list.isFetching) void list.fetchNextPage({ cancelRefetch: false })
  }
  const retry = () => {
    if (expired) void client.resetQueries({ queryKey: key, exact: true })
    else if (list.isFetchNextPageError) more()
    else void list.refetch({ cancelRefetch: false })
  }
  const clearSearch = () => {
    setSearch('')
    setQ('')
  }

  const S = msg.common.select
  const requestId = list.isError ? requestIdOf(list.error) : undefined
  let footer: ReactNode = null
  if (list.isFetchingNextPage) footer = S.loadingMore
  else if (broken)
    footer = (
      <>
        {options.length > 0 &&
          (expired ? (texts?.expired ?? S.expired) : (texts?.failed ?? S.failed))}
        {requestId && (
          <>
            {S.requestId} <CopyText value={requestId} />
          </>
        )}
        <Button variant="link" onClick={retry}>
          {expired ? (texts?.restart ?? S.restart) : msg.common.retry}
        </Button>
      </>
    )
  else if (list.hasNextPage)
    footer = (
      <Button variant="link" onClick={more}>
        {S.more}
      </Button>
    )
  else if (options.length > 0) footer = S.allShown(options.length)
  else if (q)
    footer = (
      <Button variant="link" onClick={clearSearch}>
        {S.clearSearch}
      </Button>
    )
  else
    footer = (
      <Button variant="link" onClick={retry}>
        {texts?.refresh ?? msg.common.refresh}
      </Button>
    )

  let empty: ReactNode
  if (blockedText) empty = blockedText
  else if (denied) empty = denied
  else if (loading) empty = msg.common.loading
  else if (broken) empty = expired ? (texts?.expired ?? S.expired) : (texts?.failed ?? S.failed)
  else if (q) empty = texts?.noMatch ?? msg.common.noMatch
  // 空页但还有后续页：不能断定确实没有候选
  else if (list.hasNextPage) empty = msg.common.noOptions
  else empty = emptyHint ?? msg.common.noOptions

  const labelOf = (value: string) => {
    const item = seen.current.get(value)
    return item ? itemLabel(item) : (labels?.[value] ?? value)
  }

  const common = {
    id,
    'aria-label': props['aria-label'],
    'aria-invalid': props['aria-invalid'],
    'aria-describedby': props['aria-describedby'],
    'aria-required': props['aria-required'],
    'aria-labelledby': props['aria-labelledby'],
    style: { width, maxWidth: '100%' },
    placeholder: placeholder ?? msg.common.choose,
    disabled,
    clearable,
    options,
    open: open && !disabled,
    loading: busy || (open && !blockedText && (loading || list.isFetching)),
    search: { value: search, onChange: setSearch },
    onOpenChange: (visible: boolean) => {
      if (visible) setOpen(true)
      else close()
    },
    renderValue: (o: Option) => labelOf(String(o.value)),
    emptyText: <span role="status">{empty}</span>,
    renderOption: (o: Option) => (
      <span className="block min-w-0">
        <span className="block truncate">{highlight(String(o.label ?? ''), q)}</span>
        {typeof o.description === 'string' && o.description && (
          <span className="block truncate text-xs text-muted-foreground" title={o.description}>
            {highlight(o.description, q)}
          </span>
        )}
      </span>
    ),
    onListScroll: (e: React.UIEvent<HTMLDivElement>) => {
      const el = e.currentTarget
      if (!broken && el.scrollTop + el.clientHeight >= el.scrollHeight - 1) more()
    },
    // 键盘：PageDown 读下一页；出错且没有选项时回车重试
    onInputKeyDown: (e: React.KeyboardEvent<HTMLInputElement>) => {
      if (!enabled || denied || list.isFetching) return
      if (e.key === 'PageDown' && list.hasNextPage && !broken) {
        e.preventDefault()
        more()
      } else if (e.key === 'Enter' && broken && !options.length) {
        e.preventDefault()
        retry()
      }
    },
    footer:
      !blockedText && !denied && !loading && footer ? (
        <div
          role="status"
          className="flex flex-wrap items-center gap-2 text-13 text-muted-foreground"
          onMouseDown={(e) => e.preventDefault()}
        >
          {footer}
        </div>
      ) : undefined,
  }

  if (props.multiple) {
    const { value, onChange } = props
    return (
      <Select
        {...common}
        multiple
        value={value}
        onChange={(next) =>
          onChange?.(
            next,
            next.map((v) => seen.current.get(v)).filter((c): c is C => !!c),
          )
        }
      />
    )
  }
  const { value, onChange } = props
  return (
    <Select
      {...common}
      value={value}
      onChange={(next) => {
        if (next) close()
        onChange?.(next || undefined, next ? seen.current.get(next) : undefined)
      }}
    />
  )
}
