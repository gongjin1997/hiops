import { useQuery, useQueryClient } from '@tanstack/react-query'

import { msg } from '@/i18n'
import { releaseKeys } from '../api'
import type { DeliveryProjectItem } from '@/api/schema'
import { current, label, page, reason, resolveProject, type Session } from './lookup'
import M from './messages.json'
import { Button, Field, RemoteSelect } from '@/kit'

const W = msg.release.workflows
const C = msg.common
const fresh = {
  staleTime: 0,
  gcTime: 0,
  retry: false,
  refetchOnWindowFocus: false,
  refetchOnReconnect: false,
} as const

// 读候选和选中前都按缓存里的最新身份、权限和环境核对一次：会话变了的旧结果不能用。
// 已选工程按编号单独复查（resolveProject），名称相同的首行不能代替它。
export function ProjectSelect({
  session,
  id,
  index,
  error,
  change,
}: {
  session: Session
  id?: string
  index: number
  error?: string
  change: (value: string) => void
}) {
  const client = useQueryClient()
  const { env, read, write } = session
  const enabled = read && write
  const key = [...releaseKeys.deliveryProjects(env), session.key]
  const selected = useQuery({
    ...fresh,
    enabled: enabled && !!id,
    queryKey: [...key, 'selected', id],
    queryFn: ({ signal }) => {
      if (!id || !current(client, session)) throw new Error(M.denied)
      return resolveProject(env, id, signal)
    },
  })
  const blocked = !!selected.error && reason(selected.error) === M.denied
  const feedback =
    !enabled || blocked ? M.denied : error || (selected.error && reason(selected.error))
  return (
    <Field label={W.deliveryProject} required error={feedback} data-project={String(index)}>
      <RemoteSelect<DeliveryProjectItem>
        aria-label={W.deliveryProject}
        placeholder={M.search}
        disabled={!enabled}
        clearable={false}
        queryKey={[...key, 'list']}
        fetchPage={async (q, cursor, signal) => {
          if (!current(client, session)) throw new Error(M.denied)
          const { rows, next } = await page(env, q, cursor ? [cursor] : [], signal)
          return { items: rows, nextCursor: next }
        }}
        itemLabel={label}
        deniedText={(e) => (reason(e) === M.denied ? M.denied : undefined)}
        texts={{ noMatch: M.noMatch, failed: M.failure }}
        emptyHint={M.empty}
        aria-invalid={!!feedback}
        value={id && !blocked && enabled ? id : undefined}
        labels={id && selected.data && !selected.error ? { [id]: label(selected.data) } : undefined}
        onChange={(value, item) => {
          if (!value || !item || !enabled || !current(client, session)) return
          if (value === id) void selected.refetch()
          change(value)
        }}
      />
      {enabled && selected.error && (
        <Button variant="outline" size="sm" onClick={() => void selected.refetch()}>
          {C.retry}
        </Button>
      )}
    </Field>
  )
}
