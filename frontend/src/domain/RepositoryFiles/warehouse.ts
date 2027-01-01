import { useQuery } from '@tanstack/react-query'
import type { CatalogArtifactList } from '@/api/schema'
import { envApi } from '@/lib/env'
import { api } from '@/lib/request/client'
import { warehousePackages } from './catalog'

export const useSoftwarePackages = (env: string) =>
  useQuery({
    queryKey: warehousePackages(env),
    queryFn: ({ signal }) => api.get<CatalogArtifactList>(envApi(env, '/artifacts'), { signal }),
    select: (data) => data.items,
  })
