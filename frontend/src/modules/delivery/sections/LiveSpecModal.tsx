// 从已下发的工作负载读取运行情况。每个对象与自己的部署规格比对。
import type { ReactNode } from 'react'
import { msg } from '@/i18n'
import {
  DescriptionList,
  EmptyState,
  ErrorState,
  Loading,
  Modal,
  Mono,
  Notice,
  RefreshButton,
  StatusTag,
} from '@/kit'
import { useServiceWorkloads, type WorkloadStatus, type LiveInventoryEntry } from '../api'

const L = msg.delivery.catalog.live

function compared(actual: ReactNode, value: string, expected: string | undefined) {
  if (expected === undefined) return actual
  const matches = expected === value
  return (
    <div className="flex flex-wrap items-center gap-2">
      {actual}
      <StatusTag tone={matches ? 'success' : 'warning'}>{matches ? L.same : L.differs}</StatusTag>
      {!matches && (
        <span className="break-all text-muted-foreground">
          {L.applied(expected || msg.common.empty)}
        </span>
      )}
    </div>
  )
}

function Result({ item }: { item: WorkloadStatus }) {
  const { applied, current, ready, failed } = item
  const resources = (field: 'cpu' | 'memory') => {
    const limit = field + 'Limit'
    const pair = (spec?: Record<string, string>) =>
      L.pair(spec?.[field] || msg.common.empty, spec?.[limit] || msg.common.empty)
    const actual = pair(current?.runningSpec)
    return compared(
      actual,
      actual,
      applied.runningSpec?.[field] || applied.runningSpec?.[limit]
        ? pair(applied.runningSpec)
        : undefined,
    )
  }
  const scheduled = applied.kind === 'DaemonSet'
  const state = !current ? L.missing : failed ? L.failed : ready ? L.ready : L.waiting
  return (
    <div className="flex flex-col gap-2">
      <div className="flex flex-wrap items-center gap-2">
        <Mono>{[applied.kind, applied.namespace, applied.name].join('/')}</Mono>
        <StatusTag tone={!current || failed ? 'error' : ready ? 'success' : 'warning'}>
          {state}
        </StatusTag>
      </div>
      {current && (
        <DescriptionList
          columns={1}
          layout="horizontal"
          items={[
            {
              label: applied.kind === 'Job' ? L.completions : L.replicas,
              value: compared(
                L.replicasValue(current.readyReplicas, current.desiredReplicas),
                String(current.desiredReplicas),
                scheduled ? undefined : String(applied.desiredReplicas),
              ),
            },
            {
              label: L.images,
              value: compared(
                <div className="flex min-w-0 flex-col gap-0.5">
                  {current.images?.map((image, i) => (
                    <Mono key={i}>{image}</Mono>
                  ))}
                  {!current.images?.length && msg.common.empty}
                </div>,
                (current.images ?? []).join(', '),
                applied.images?.length ? applied.images.join(', ') : undefined,
              ),
            },
            { label: L.cpu, value: resources('cpu') },
            { label: L.memory, value: resources('memory') },
          ]}
        />
      )}
    </div>
  )
}

export function LiveSpecModal({
  env,
  entry,
  onClose,
}: {
  env: string
  entry: LiveInventoryEntry
  onClose: () => void
}) {
  const q = useServiceWorkloads(env, entry.product, entry.serviceName)
  const refresh = () => void q.refetch()
  const changed = !!entry.lastExecutionId && entry.lastExecutionId !== q.data?.appliedRunId
  return (
    <Modal
      open
      width={800}
      title={L.title(entry.serviceName)}
      description={L.intro}
      onClose={onClose}
    >
      {q.isLoading ? (
        <Loading />
      ) : q.error ? (
        <ErrorState error={q.error} onRetry={refresh} />
      ) : (
        <div className="flex flex-col gap-3">
          <div className="flex items-center justify-between gap-2">
            {changed ? (
              <Notice type="warning">{L.changed}</Notice>
            ) : (
              <span>{L.count(q.data?.items?.length ?? 0)}</span>
            )}
            <RefreshButton
              onRefresh={refresh}
              refreshing={q.isFetching}
              updatedAt={q.dataUpdatedAt}
            />
          </div>
          {q.data?.items?.length ? (
            q.data.items.map((item) => (
              <Result
                key={`${item.applied.kind}/${item.applied.namespace}/${item.applied.name}`}
                item={item}
              />
            ))
          ) : (
            <EmptyState title={L.empty} />
          )}
        </div>
      )}
    </Modal>
  )
}
