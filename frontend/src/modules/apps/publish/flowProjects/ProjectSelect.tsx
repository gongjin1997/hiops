import { useQueryClient } from '@tanstack/react-query'
import type { DeliveryProjectItem } from '@/api/schema'
import { msg } from '@/i18n'
import { Field, RemoteSelect } from '@/kit'
import { projectListKey } from '@/lib/overview/projects'
import { isApiError } from '@/lib/request/errors'
import { current, type Session } from '../workflowSession'
import { label, page } from './lookup'
import M from './messages.json'

const W = msg.release.workflows

export function ProjectSelect({
  session,
  id,
  busy,
  error,
  change,
}: {
  session: Session
  id?: string
  busy: boolean
  error?: string
  change: (value: string) => void
}) {
  const client = useQueryClient()
  const { env, read, execute } = session
  const enabled = read && execute
  const active = () => enabled && current(client, session)
  return (
    <Field label={W.deliveryProject} required error={enabled ? error : M.denied}>
      <RemoteSelect<DeliveryProjectItem>
        aria-label={W.deliveryProject}
        placeholder={M.search}
        disabled={!enabled || busy}
        clearable={false}
        queryKey={[...projectListKey(env), 'workflow', session.key]}
        fetchPage={async (q, cursor, signal) => {
          if (!active()) throw new Error(M.denied)
          return page(env, q, cursor, signal, active)
        }}
        itemLabel={label}
        itemDisabled={(row) => (row.status === 'abandoned' ? M.abandoned : undefined)}
        deniedText={(e) =>
          isApiError(e) && [401, 403, 404].includes(e.status) ? M.denied : undefined
        }
        texts={{ noMatch: M.noMatch, failed: M.failure }}
        emptyHint={M.empty}
        aria-invalid={!enabled || !!error}
        value={enabled ? id : undefined}
        onChange={(value, item) => {
          if (value && value === item?.id && item.status !== 'abandoned' && !busy && active())
            change(value)
        }}
      />
    </Field>
  )
}
