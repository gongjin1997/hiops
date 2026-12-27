import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { currentScope } from '@/domain/ManifestCandidates/access'
import {
  InvalidSource,
  snapshotPage,
  versionPage,
  type Request,
  type Snapshot,
  type Target,
  type Version,
} from '@/domain/ManifestCandidates/catalog'
import M from '../manifestMessages.json'

const fresh = {
  retry: false,
  staleTime: 0,
  gcTime: 0,
  refetchOnWindowFocus: false,
  refetchOnReconnect: false,
} as const

export function usePreviewChoices(scope: string, target: Target, source?: string) {
  const client = useQueryClient()
  const authorized = () => currentScope(client, target.env, 'config.file:read') === scope
  const request = (signal: AbortSignal) => ({
    signal,
    current: () => !signal.aborted && authorized(),
  })
  const [picked, setPicked] = useState<Version>()
  const [snapshot, setSnapshot] = useState<Snapshot>()
  const [manual, setManual] = useState(false)
  const [failure, setFailure] = useState<unknown>()
  const [attempt, setAttempt] = useState(0)
  const key = ['config', 'preview', scope, target, source, attempt]
  const versions = useQuery({
    ...fresh,
    queryKey: [...key, 'versions'],
    enabled: !failure,
    queryFn: ({ signal }) => versionPage(target, source, '', '', request(signal)),
  })
  const options = versions.data?.items
  // 有来源的修订不能因为来源不在第一页就默认选另一个版本。
  const version = picked ?? (source ? options?.find((v) => v.id === source) : options?.[0])
  const snapshots = useQuery({
    ...fresh,
    queryKey: [...key, 'snapshots', version?.id],
    enabled: !!version && !failure && !versions.error,
    queryFn: ({ signal }) => snapshotPage(target, version!, '', '', request(signal)),
  })
  const error = failure || versions.error || snapshots.error
  const loading = versions.isFetching || snapshots.isFetching
  const fixed: Snapshot = { product: version?.product ?? '', name: '', ref: 'current' }
  const params = manual ? snapshot : fixed
  const reject = (reason: unknown) => {
    if (!authorized()) return
    setFailure(reason)
    setPicked(undefined)
    setSnapshot(undefined)
    setManual(true)
  }
  const retry = () => {
    setAttempt((n) => n + 1)
    setFailure(undefined)
    setPicked(undefined)
    setSnapshot(undefined)
    setManual(true)
  }
  return {
    error,
    loading,
    attempt,
    version,
    params,
    fixed,
    authorized,
    reject,
    retry,
    request,
    versions: versions.data,
    snapshots: snapshots.data,
    chooseVersion: (v: Version) => {
      if (!authorized() || v.id === version?.id) return
      setPicked(v)
      setSnapshot(undefined)
      if (params?.ref !== 'current') setManual(true)
    },
    chooseSnapshot: (s: Snapshot) => {
      if (!authorized() || s.product !== version?.product) return
      setSnapshot(s)
      setManual(true)
    },
  }
}

// 工程可更换快照。按原编号重新查询，缺失或查询失败都不能回退到 current。
export async function verifySnapshot(
  target: Target,
  version: Version,
  source: Snapshot,
  request: Request,
) {
  if (source.product !== version.product) throw new InvalidSource(M.snapshot)
  if (source.ref === 'current') return
  const seen = new Set<string>()
  let cursor = ''
  while (!seen.has(cursor)) {
    seen.add(cursor)
    const page = await snapshotPage(target, version, source.ref, cursor, request)
    if (page.items.some((s) => s.ref === source.ref && s.product === source.product)) return
    if (!page.nextCursor) break
    cursor = page.nextCursor
  }
  throw new InvalidSource(M.snapshot)
}
