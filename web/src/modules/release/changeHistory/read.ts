import { useQuery } from '@tanstack/react-query'
import { envApi } from '@/lib/env'
import { api, enc } from '@/lib/request/client'
import { releaseKeys, type ChangeDetail, type ChangePlan, type ReleaseRecord } from '../api'
import type { Access } from '../catalog/access'
import { check, fresh, valid } from '../catalog/data'
import {
  BatchVerifyError,
  plannedBatches,
  readArchive,
  readPlans,
  results,
  type Batch,
} from './model'
import M from './messages.json'

async function read<T>(s: Access, path: string, signal: AbortSignal) {
  check(s, signal)
  const result = await api.get<T>(envApi(s.env, path), {
    signal,
    expectedStatus: 200,
    headers: { 'Cache-Control': 'no-store' },
    get skipAuthRedirect() {
      return signal.aborted || !s.current()
    },
  })
  check(s, signal)
  return result
}
export function usePlans(s: Access) {
  return useQuery({
    ...fresh,
    queryKey: [...releaseKeys.changes(s.env), s.key],
    queryFn: async ({ signal }) =>
      readPlans(await read<ChangePlan[] | { items: ChangePlan[] }>(s, '/changes', signal), s.env),
  })
}
export function useArchive(s: Access, id: string) {
  return useQuery({
    ...fresh,
    queryKey: [...releaseKeys.change(s.env, id), s.key],
    queryFn: async ({ signal }) => {
      if (!valid(id)) throw new Error(M.invalid)
      const data = readArchive(
        await read<ChangeDetail>(s, '/changes/' + enc(id), signal),
        s.env,
        id,
      )
      return { ...data, planned: plannedBatches(data, s.env) }
    },
    refetchInterval: (q) =>
      !q.state.error && q.state.data?.plan.state === 'running' ? 3000 : false,
  })
}
export function useBatch(s: Access, plan: ChangePlan, batch: Batch) {
  const id = !batch.ambiguous ? batch.link?.releaseId : undefined
  return useQuery({
    ...fresh,
    queryKey: [
      ...releaseKeys.change(s.env, plan.id),
      s.key,
      plan.revision,
      batch.index,
      id,
      batch.ids,
    ],
    enabled: !!id,
    queryFn: async ({ signal }) => {
      if (!id || !valid(id)) throw new BatchVerifyError('unknown', M.issueUnknown)
      const row = await read<ReleaseRecord>(s, '/releases/' + enc(id), signal)
      const rows = results(s.env, plan, batch, row)
      return { env: s.env, releaseId: row.id, status: row.status, rows }
    },
    refetchInterval: (q) =>
      !q.state.error && ['queued', 'running'].includes(q.state.data?.status ?? '') ? 3000 : false,
  })
}
