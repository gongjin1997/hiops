import { useQueryClient } from '@tanstack/react-query'
import { useCallback } from 'react'

/** 改完东西以后让相关的数据重新读：refresh('installs', 'hosts') */
export function useRefresh() {
  const client = useQueryClient()
  return useCallback(
    (...keys: string[]) =>
      Promise.all(keys.map((k) => client.invalidateQueries({ queryKey: [k] }))),
    [client],
  )
}
