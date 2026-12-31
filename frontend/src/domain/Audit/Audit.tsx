// 审计记录的列和详情（页面设计「审计日志」「操作日志」）：环境审计和平台操作日志是同一种记录，两个页面用同一份。
import { msg } from '@/i18n'
import { CodeViewer } from '@/domain/Code/Code'
import {
  formatAuditAction,
  formatAuditActor,
  formatAuditObject,
  formatAuditResourceType,
  isLongAuditId,
} from '@/lib/audit/format'
import { labelOf } from '@/lib/status'
import {
  type Column,
  CopyText,
  DescriptionList,
  Digits,
  FormDrawer,
  Hint,
  Mono,
  NameLink,
  Person,
  SectionTitle,
  Status,
  StatusBadge,
  Time,
  TIME_WIDTH,
} from '@/kit'

const T = msg.audit

/** 统一审计记录（backend/internal/audit UnifiedAuditEntry）。 */
export interface AuditEntry {
  id: number
  projectId?: string
  occurredAt: string
  actorType: string
  actorId: string
  actorName: string
  action: string
  resourceType: string
  resourceId: string
  outcome: string
  sourceIp: string
  requestId: string
  detail?: Record<string, unknown>
  signature: string
  signAlgorithm: string
  signKeyId?: string
  verified: boolean
  verificationStatus: 'verified' | 'unsigned' | 'invalid' | string
}

export const auditColumns = (
  open: (entry: AuditEntry) => void,
  disabled = false,
): Column<AuditEntry>[] => [
  {
    key: 'time',
    title: T.cols.time,
    width: TIME_WIDTH,
    render: (_, r) => <Time value={r.occurredAt} />,
  },
  {
    key: 'actor',
    title: T.cols.actor,
    width: 140,
    render: (_, r) => (
      <Person
        name={formatAuditActor(r.actorName, r.actorId)}
        username={
          r.actorType !== 'user' ? labelOf(T.actorType, r.actorType, 'audit.actorType') : undefined
        }
      />
    ),
  },
  {
    key: 'eventAction',
    phone: 'title',
    title: T.cols.action,
    width: 180,
    render: (_, r) => (
      <NameLink disabled={disabled} onClick={() => open(r)}>
        <span title={r.action}>{formatAuditAction(r.action)}</span>
      </NameLink>
    ),
  },
  {
    key: 'object',
    title: T.cols.object,
    render: (_, r) => {
      const obj = formatAuditObject(r.resourceType, r.resourceId)
      return obj.title ? <span title={obj.title}>{obj.text}</span> : msg.common.empty
    },
  },
  {
    key: 'outcome',
    phone: 'corner',
    title: T.cols.outcome,
    width: 96,
    render: (_, r) => <Status domain="auditOutcome" value={r.outcome} />,
  },
  {
    key: 'source',
    title: T.cols.source,
    width: 136,
    defaultHidden: true,
    render: (_, r) => <Digits>{r.sourceIp || msg.common.empty}</Digits>,
  },
]

export function AuditDrawer({
  entry: open,
  title,
  onClose,
}: {
  entry: AuditEntry | null
  title: (action: string) => string
  onClose: () => void
}) {
  return (
    <FormDrawer
      open={!!open}
      title={open ? title(formatAuditAction(open.action)) : ''}
      onClose={onClose}
      onSubmit={onClose}
      readOnly
    >
      {open && (
        <div className="flex flex-col gap-6">
          <DescriptionList
            columns={2}
            items={[
              { label: T.cols.time, value: <Time value={open.occurredAt} /> },
              {
                label: T.cols.actor,
                value:
                  open.actorId && isLongAuditId(open.actorId) ? (
                    <div className="flex flex-wrap items-center gap-2">
                      <Person name={formatAuditActor(open.actorName, open.actorId)} />
                      <CopyText value={open.actorId} />
                    </div>
                  ) : (
                    <Person
                      name={formatAuditActor(open.actorName, open.actorId)}
                      username={open.actorId}
                    />
                  ),
              },
              {
                label: T.cols.action,
                value: (
                  <div className="flex flex-wrap items-center gap-2">
                    <span>{formatAuditAction(open.action)}</span>
                    <Mono>{open.action}</Mono>
                  </div>
                ),
              },
              {
                label: T.cols.outcome,
                value: <Status domain="auditOutcome" value={open.outcome} />,
              },
              {
                label: T.cols.object,
                value:
                  open.resourceType || open.resourceId ? (
                    <div className="flex flex-wrap items-center gap-2">
                      {open.resourceType && (
                        <span>{formatAuditResourceType(open.resourceType)}</span>
                      )}
                      {open.resourceId &&
                        (isLongAuditId(open.resourceId) ? (
                          <CopyText value={open.resourceId} />
                        ) : (
                          <Mono>{open.resourceId}</Mono>
                        ))}
                    </div>
                  ) : (
                    msg.common.empty
                  ),
              },
              { label: T.cols.source, value: <Digits>{open.sourceIp}</Digits> },
              { label: T.recordId, value: <CopyText value={String(open.id)} /> },
              {
                label: T.requestId,
                value: open.requestId ? (
                  <CopyText
                    value={open.requestId}
                    head={isLongAuditId(open.requestId) ? 8 : undefined}
                  />
                ) : (
                  msg.common.empty
                ),
              },
              {
                label: T.sign,
                value: <StatusBadge domain="auditSign" value={open.verificationStatus} />,
              },
            ]}
          />
          <div className="flex flex-col gap-3">
            <SectionTitle>{T.data}</SectionTitle>
            {Object.keys(open.detail ?? {}).length ? (
              <>
                <Hint>{T.redactedNote}</Hint>
                <CodeViewer
                  value={JSON.stringify(open.detail, null, 2)}
                  language="json"
                  ariaLabel={T.data}
                  minHeight={160}
                />
              </>
            ) : (
              <Hint>{T.noData}</Hint>
            )}
          </div>
        </div>
      )}
    </FormDrawer>
  )
}
