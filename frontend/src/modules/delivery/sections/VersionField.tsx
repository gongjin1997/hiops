import type { ProductVersionList, ProductVersionListItem } from '@/api/schema'
import { RemoteSelect, type RemoteSelectSingleProps } from '@/kit'
import { msg } from '@/i18n'
import { formatTime } from '@/lib/format'
import { deliveryKeys, readVersionPage } from '../api'

const C = msg.delivery.create
const V = msg.delivery.versions
const label = (v: ProductVersionListItem) => `${v.name || v.product} ${v.version}`
function choices(page: ProductVersionList, exclude?: string) {
  return {
    nextCursor: page.nextCursor,
    items: page.items
      .filter((v) => v.id !== exclude)
      .map((v) => ({
        ...v,
        description: [
          v.disabledAt && V.disabledTag,
          v.signedVerified ? C.signed : C.unsigned,
          C.importedAt(formatTime(v.createdAt)),
        ]
          .filter(Boolean)
          .join(msg.common.titleSep),
      })),
  }
}

type Props = Pick<
  RemoteSelectSingleProps<ProductVersionListItem>,
  | 'value'
  | 'onChange'
  | 'aria-label'
  | 'id'
  | 'disabled'
  | 'loading'
  | 'placeholder'
  | 'aria-required'
  | 'aria-describedby'
  | 'aria-invalid'
  | 'emptyHint'
  | 'itemDisabled'
> & {
  env: string
  first?: ProductVersionList
  current?: ProductVersionListItem
  exclude?: string
}

// 部署、规划、版本对比共享产品版本的分页、筛选和显示。可用性由用途决定。
export function VersionField({ env, first, current, exclude, ...props }: Props) {
  return (
    <RemoteSelect<ProductVersionListItem>
      {...props}
      clearable={false}
      queryKey={deliveryKeys.envVersions(env)}
      initialPage={first && choices(first, exclude)}
      labels={current ? { [current.id]: label(current) } : undefined}
      fetchPage={async (q, cursor, signal) =>
        choices(await readVersionPage(env, { cursor, q }, signal), exclude)
      }
      itemLabel={label}
    />
  )
}
