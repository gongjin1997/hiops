import { useCallback, useContext, useSyncExternalStore } from 'react'
import { QueryClientContext, hashKey } from '@tanstack/react-query'
import { authKeys, type BootstrapInfo } from '@/lib/auth'
import { appQueryClient } from '@/lib/query'
import { siteTimezone } from './calendar'

const bootstrapHash = hashKey(authKeys.bootstrap)
const setting = (data?: BootstrapInfo) => siteTimezone(data?.site?.timezone)

export function currentSiteTimezone() {
  return setting(appQueryClient.getQueryData<BootstrapInfo>(authKeys.bootstrap))
}

// 仅订阅外壳加载的现场配置。表格单元格不单独发起请求，也可在独立组件示例中使用。
export function useDisplayTimezone() {
  const client = useContext(QueryClientContext) ?? appQueryClient
  const subscribe = useCallback(
    (update: () => void) =>
      client.getQueryCache().subscribe((event) => {
        if (
          event.query.queryHash === bootstrapHash &&
          (event.type === 'updated' || event.type === 'removed')
        )
          update()
      }),
    [client],
  )
  const snapshot = () => setting(client.getQueryData<BootstrapInfo>(authKeys.bootstrap))
  return useSyncExternalStore(subscribe, snapshot, snapshot)
}
