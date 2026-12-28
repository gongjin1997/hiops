import type { ProductVersionCandidate, ProductVersionCandidates } from '@/api/schema'

import { msg } from '@/i18n'
import { envApi } from '@/lib/env'
import { api } from '@/lib/request/client'
import L from './messages.json'
import { RemoteSelect } from '@/kit'

export const versionLabel = (v: { product: string; version: string; name?: string }) =>
  [v.product, v.version, v.name].filter(Boolean).join(msg.common.titleSep)

/** 选本环境能用的产品版本，值是版本编号。 */
export function VersionChoice({
  env,
  value,
  disabled,
  onChange,
}: {
  env: string
  value?: string
  disabled?: boolean
  onChange: (version: ProductVersionCandidate) => void
}) {
  return (
    <RemoteSelect<ProductVersionCandidate>
      aria-label={L.label}
      placeholder={L.placeholder}
      clearable={false}
      disabled={disabled}
      queryKey={[env, 'product-version-candidates']}
      fetchPage={(q, cursor, signal) =>
        api.get<ProductVersionCandidates>(envApi(env, '/product-versions/candidates'), {
          query: { q, limit: 20, cursor },
          signal,
        })
      }
      itemLabel={versionLabel}
      texts={{ noMatch: L.noMatch }}
      emptyHint={L.empty}
      value={value}
      onChange={(id, item) => {
        if (item && id !== value) onChange(item)
      }}
    />
  )
}
