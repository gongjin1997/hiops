import { useLayoutEffect, useRef, useState } from 'react'
import { useInfiniteQuery } from '@tanstack/react-query'

import type { VersionFileCandidate, VersionFileCandidates } from '@/api/schema'
import { msg } from '@/i18n'
import { useNavigation } from '@/lib/auth'
import { envApi } from '@/lib/env'
import { api, enc } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import { VersionChoice } from '@/domain/VersionChoice/VersionChoice'
import type { Option } from '@/domain/VersionChoice/candidates'
import { useKitScope } from '../kitVersions/candidates'
import D from './connectionMessages.json'
import { readConnections } from '../api'
import M from '../stepMessages.json'
import { type CandidateLike, Hint, Input, Notice, PickList, RemoteSelect } from '@/kit'

const C = msg.common
const nextCursor = (page: { nextCursor?: string }, _: unknown, _last: string, cursors: string[]) =>
  page.nextCursor && !cursors.includes(page.nextCursor) ? page.nextCursor : undefined

// 连接按名称引用：候选的值是名称。名称为空或回执残缺按读取失败处理。
async function readConnectionNames(env: string, q: string, cursor: string, signal: AbortSignal) {
  const page = await readConnections(env, q, cursor, signal)
  if (
    !Array.isArray(page?.items) ||
    page.items.some((row) => typeof row?.name !== 'string' || !row.name.trim()) ||
    (page.nextCursor !== undefined && typeof page.nextCursor !== 'string')
  )
    throw new Error(C.errors.readFailed)
  return {
    items: page.items.map(({ name, disabled, disabledReason }): CandidateLike => ({
      id: name,
      name,
      disabled,
      disabledReason,
    })),
    nextCursor: page.nextCursor,
  }
}

export function ConnectionChoice({
  env,
  value,
  disabled,
  onSelect,
}: {
  env: string
  value: string
  disabled?: boolean
  onSelect: (name: string) => void
}) {
  const nav = useNavigation(env)
  const grants = nav.data?.permissions ?? []
  const sameEnv = nav.data?.environmentId === env
  const canRead =
    !nav.error && (!nav.data?.environmentId || sameEnv) && grants.includes('deploy.template:read')
  const canRegister =
    sameEnv &&
    !nav.isFetching &&
    grants.includes('env.settings:read') &&
    grants.includes('env.settings:write')
  // 只有无搜索条件、读完且确实为空时才提示去登记；禁用项照常列出，不算空
  const empty = (
    <div className="flex flex-col gap-1">
      <span>{canRegister ? D.empty : D.ask}</span>
      {canRegister && (
        <a
          href={`/console/admin/environments/${enc(env)}/database-connections`}
          target="_blank"
          rel="noopener noreferrer"
          title={D.newTab}
        >
          {D.register}
        </a>
      )}
    </div>
  )
  return (
    <RemoteSelect
      aria-label={msg.apps.components.connection}
      placeholder={M.connectionHint}
      clearable={false}
      disabled={disabled}
      value={value || undefined}
      queryKey={[env, 'apps', 'connections']}
      fetchPage={(q, cursor, signal) => readConnectionNames(env, q, cursor, signal)}
      blockedText={
        nav.isLoading
          ? C.loading
          : nav.error
            ? C.errors.readFailed
            : !canRead
              ? D.denied
              : undefined
      }
      deniedText={(e) => (isApiError(e) && [401, 403].includes(e.status) ? D.denied : undefined)}
      texts={{ failed: C.errors.readFailed, refresh: D.refresh }}
      emptyHint={empty}
      onChange={(name, item) => {
        if (name && item && !item.disabled) onSelect(name)
      }}
    />
  )
}

export type KitSelection = { version: string; item: VersionFileCandidate }
type KitProps = {
  env: string
  selected?: KitSelection
  select: (choice?: KitSelection) => void
  validation?: {
    scope: string
    pending: string
    blocked: (item: VersionFileCandidate) => string | undefined
    note: string
  }
}

export function KitFiles(props: KitProps) {
  const { env, validation, selected, select } = props
  const scope = useKitScope(env, validation?.scope)
  const prior = useRef(scope)
  useLayoutEffect(() => {
    if ((!scope || prior.current !== scope) && (selected || validation?.pending)) select(undefined)
    prior.current = scope
  }, [scope, selected, validation?.pending, select])
  if (!scope) return <Notice type="warning">{M.noAccess}</Notice>
  return <KitPicker key={scope} {...props} scope={scope} />
}

function KitPicker({ env, scope, selected, select, validation }: KitProps & { scope: string }) {
  const [option, setOption] = useState<Option>()
  const version = option?.value ?? ''
  const [q, setQ] = useState('')
  const path = envApi(env, '/product-versions')
  const files = useInfiniteQuery({
    queryKey: [env, 'apps', 'step-files', version, q, scope],
    enabled: !!version,
    gcTime: 0,
    retry: false,
    initialPageParam: '',
    getNextPageParam: nextCursor,
    queryFn: ({ signal, pageParam }) =>
      api.get<VersionFileCandidates>(path + '/' + enc(version) + '/files', {
        signal,
        query: { q, limit: 15, cursor: pageParam },
      }),
  })
  const items = new Map(
    files.data?.pages.flatMap((p) => p.items).map((item) => [item.relPath, item]),
  )
  useLayoutEffect(() => {
    if (files.isError && (selected || validation?.pending)) select(undefined)
  }, [files.isError, selected, validation?.pending, select])

  return (
    <div className="flex flex-col gap-2">
      <VersionChoice
        env={env}
        scope={scope}
        selected={option}
        change={(next) => {
          select(undefined)
          setQ('')
          setOption(next)
        }}
      />
      {version && (
        <>
          <Input
            aria-label={M.kitSearch}
            placeholder={M.kitSearch}
            value={q}
            onChange={(e) => {
              select(undefined)
              setQ(e.target.value)
            }}
          />
          <PickList
            label={M.kitList}
            loading={files.isLoading}
            error={files.isError ? C.errors.readFailed : undefined}
            onRetry={() => void files.refetch()}
            empty={C.noOptions}
            items={[...items.values()].map((item) => {
              const reason = validation?.blocked(item)
              const invalid =
                !!reason ||
                item.disabled ||
                !/^[a-f\d]{64}$/i.test(item.sha256) ||
                item.id !== item.relPath
              return {
                key: item.relPath,
                title: item.relPath,
                disabled: invalid,
                meta: [
                  invalid ? reason || item.disabledReason || M.noHash : item.sha256,
                  ...(item.sizeBytes != null ? [`${item.sizeBytes} ${M.bytes}`] : []),
                ],
              }
            })}
            selected={selected?.item.relPath}
            pending={validation?.pending}
            onPick={(key) => {
              const item = items.get(key)
              if (item) select({ version, item })
            }}
            onMore={files.hasNextPage ? () => void files.fetchNextPage() : undefined}
            loadingMore={files.isFetching}
          />
        </>
      )}
      <Hint>{validation?.note ?? M.versionNote}</Hint>
    </div>
  )
}
