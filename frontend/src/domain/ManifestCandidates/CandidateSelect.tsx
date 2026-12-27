import { useId } from 'react'
import { isApiError } from '@/lib/request/errors'
import { InvalidSource, type Page, type Request } from './catalog'
import X from './candidateMessages.json'
import { type CandidateLike, RemoteSelect } from '@/kit'

type Option = { label: string; value: string }
type Props<T> = {
  busy?: boolean
  label: string
  placeholder: string
  empty: string
  noMatch: string
  initial: Page<T>
  fixed?: T
  value?: T
  option: (item: T) => Option
  read: (q: string, cursor: string, request: Request) => Promise<Page<T>>
  authorized: () => boolean
  choose: (value: T) => void
  reject: (error: unknown) => void
}
type Row<T> = CandidateLike & { raw: T }

// 来源不可用（错属、无权、不存在、请求本身不合法）交给页面整体处理；游标失效可从头读；搜索条件无效只能改搜索词。
const rejected = (e: unknown) =>
  e instanceof InvalidSource ||
  (isApiError(e) &&
    [400, 401, 403, 404].includes(e.status) &&
    !(e.status === 400 && ['cursor', 'q'].includes(String(e.details.field))))
const badQuery = (e: unknown) => isApiError(e) && e.status === 400 && e.details.field === 'q'

// 清单预览的版本和参数来源：底座的远程下拉。页面已读的首页直接显示；fixed（如“当前参数”）排在无搜索的首页最前。
// 每次读取和选中都先确认授权仍然有效，迟到的结果不用。
export function CandidateSelect<T>({
  busy,
  label,
  placeholder,
  empty,
  noMatch,
  initial,
  fixed,
  value,
  option,
  read,
  authorized,
  choose,
  reject,
}: Props<T>) {
  const instance = useId()
  const row = (item: T): Row<T> => {
    const { value: id, label: name } = option(item)
    return { id, name, raw: item }
  }
  const withFixed = (items: T[], first: boolean) =>
    (fixed && first ? [fixed, ...items] : items).map(row)
  const current = value ? option(value) : undefined
  return (
    <RemoteSelect<Row<T>>
      aria-label={label}
      placeholder={placeholder}
      clearable={false}
      loading={busy}
      queryKey={['manifest-candidates', instance]}
      initialPage={{ items: withFixed(initial.items, true), nextCursor: initial.nextCursor }}
      fetchPage={async (q, cursor, signal) => {
        const live = () => !signal.aborted && authorized()
        if (!live()) throw new Error(X.failed)
        const page = await read(q, cursor, { current: live, signal })
        if (!live()) throw new Error(X.failed)
        return { items: withFixed(page.items, !q && !cursor), nextCursor: page.nextCursor }
      }}
      deniedText={(e) => (badQuery(e) ? X.query : rejected(e) ? X.failed : undefined)}
      texts={{ noMatch, failed: X.failed, expired: X.cursor, restart: X.restart }}
      emptyHint={empty}
      value={current?.value}
      labels={current ? { [current.value]: current.label } : undefined}
      onChange={(_, item) => {
        if (item && authorized()) choose(item.raw)
      }}
      onLoad={({ error }) => {
        if (error && rejected(error)) reject(error)
      }}
    />
  )
}
