import { envHref } from '@/lib/env'
import { middleEllipsis } from '@/lib/format'
import { CopyText, NameLink } from '@/kit'

export function ConfigRevisionLink({
  env,
  id,
  canRead,
  head = 8,
}: {
  env: string
  id?: string
  canRead: boolean
  head?: number
}) {
  return (
    <CopyText
      value={id}
      head={head}
      display={
        id && canRead ? (
          <NameLink to={envHref(env, `config/files?versionId=${encodeURIComponent(id)}`)}>
            {middleEllipsis(id, head)}
          </NameLink>
        ) : undefined
      }
    />
  )
}
