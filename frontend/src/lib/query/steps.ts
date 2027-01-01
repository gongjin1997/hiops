// 步骤可用性由当前环境决定。模板、组件和部署读取同一份结果，登记脚本或连接后由同一查询更新。
import { useQuery } from '@tanstack/react-query'
import type { DeployStepTypeList } from '@/api/schema'
import { envApi } from '@/lib/env'
import { api } from '@/lib/request/client'

export const stepTypesKey = (env: string) => [env, 'apps', 'step-types'] as const

export const useStepTypes = (env: string) =>
  useQuery({
    queryKey: stepTypesKey(env),
    queryFn: ({ signal }) =>
      api.get<DeployStepTypeList>(envApi(env, '/deploy/step-types'), { signal }),
    select: (d) => d.items,
    staleTime: 0,
    gcTime: 0,
    retry: false,
    refetchOnWindowFocus: false,
  })
