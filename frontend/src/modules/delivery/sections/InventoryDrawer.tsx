import { ConfigRevisionLink } from '@/domain/RepositoryFiles/ConfigRevisionLink'
import { type Key, useState } from 'react'
import { msg } from '@/i18n'
import { formatTarget } from '@/lib/format'
import { usePermissions } from '@/lib/auth'
import { envHref } from '@/lib/env'
import { deploymentRecordHref } from '@/lib/executions/links'
import { useAction } from '@/lib/query/action'
import { enc } from '@/lib/request/client'
import { labelOf } from '@/lib/status'
import {
  type Column,
  CopyText,
  DataTable,
  DescriptionList,
  FormDrawer,
  Mono,
  NameLink,
  Person,
  SectionTitle,
  Segmented,
  Status,
  Time,
  TIME_WIDTH,
  useConfirm,
} from '@/kit'
import {
  acknowledgeInventoryExternalEvents,
  deliveryKeys,
  type InventoryExternalEvent,
  type LiveInventoryEntry,
  useInventoryChanges,
} from '../api'

const C = msg.delivery.catalog
const blank = msg.common.empty

function Evidence({
  entry,
  env,
  canDeploy,
  canReadConfig,
}: {
  entry: LiveInventoryEntry
  env: string
  canDeploy: boolean
  canReadConfig: boolean
}) {
  const { project, installation: i } = entry
  return (
    <>
      <SectionTitle>{C.deliveryEvidence}</SectionTitle>
      <DescriptionList
        columns={2}
        items={[
          {
            label: C.project,
            value: project ? (
              <NameLink
                to={envHref(
                  env,
                  `delivery/projects/${enc(project.id)}${project.acceptedAt ? '/accept' : ''}`,
                )}
              >
                {project.name}
              </NameLink>
            ) : (
              blank
            ),
          },
          {
            label: C.projectState,
            value: project ? <Status domain="project" value={project.status} /> : blank,
          },
          { label: C.instanceCols.version, value: <Mono>{entry.version || blank}</Mono> },
          {
            label: C.instanceCols.previousVersion,
            value: <Mono>{entry.previousVersion || blank}</Mono>,
          },
          {
            label: C.instanceCols.template,
            value: <Mono>{entry.templateVersion || entry.templateRef || blank}</Mono>,
          },
          { label: C.acceptedAt, value: <Time value={project?.acceptedAt} /> },
          { label: C.signedAt, value: <Time value={project?.signedAt} /> },
          {
            label: C.instanceCols.artifact,
            value: entry.artifactDigest ? <CopyText value={entry.artifactDigest} /> : blank,
          },
          {
            label: C.instanceCols.params,
            value: entry.paramSnapshotDigest ? (
              <CopyText value={entry.paramSnapshotDigest} />
            ) : (
              blank
            ),
          },
        ]}
      />
      {entry.targetKind === 'host' && (
        <>
          <SectionTitle>{C.installEvidence}</SectionTitle>
          <p className="text-muted-foreground">{i ? C.installHint : C.emptyInstallation}</p>
          {i && (
            <DescriptionList
              columns={2}
              items={[
                { label: C.application, value: <Mono>{i.application}</Mono> },
                {
                  label: C.package,
                  value: canDeploy ? (
                    <NameLink to={deploymentRecordHref(env, 'release', i.releaseId)}>
                      {i.artifactName} {i.artifactVersion}
                    </NameLink>
                  ) : (
                    <Mono>
                      {i.artifactName} {i.artifactVersion}
                    </Mono>
                  ),
                },
                { label: C.installationTime, value: <Time value={i.installedAt} /> },
                { label: C.instanceCols.artifact, value: <CopyText value={i.artifactSha256} /> },
                {
                  label: C.configRevision,
                  value: (
                    <ConfigRevisionLink env={env} id={i.configVersionId} canRead={canReadConfig} />
                  ),
                },
                { label: C.configDigest, value: <CopyText value={i.configSha256} /> },
              ]}
            />
          )}
        </>
      )}
    </>
  )
}

export function InventoryDrawer({
  entry,
  env,
  canExec,
  close,
}: {
  entry: LiveInventoryEntry
  env: string
  canExec: boolean
  close: () => void
}) {
  const perms = usePermissions(env)
  const canDeploy = perms.has('deploy.record:read')
  const confirm = useConfirm()
  const [reviewed, setReviewed] = useState(false)
  const [paging, setPaging] = useState({ page: 1, pageSize: 20 })
  const state = reviewed ? 'reviewed' : 'pending'
  const changes = useInventoryChanges(env, entry, state, paging.page, paging.pageSize)
  const rows = changes.isSuccess ? changes.data.items : undefined
  const [checked, setChecked] = useState<Key[]>([])
  const selected = rows?.filter((row) => checked.includes(row.id)) ?? []
  const acknowledge = useAction(
    (eventIds: string[]) =>
      acknowledgeInventoryExternalEvents(env, {
        serviceName: entry.serviceName,
        targetKey: entry.targetKey,
        eventIds,
      }),
    {
      invalidate: [deliveryKeys.inventory(env, entry.product)],
      success: (r) => C.acknowledgedExternal(r.acknowledged),
      onSuccess: () => {
        setChecked([])
        setPaging((p) => ({ ...p, page: 1 }))
      },
    },
  )
  const review = () => {
    if (!selected.length || changes.isFetching || reviewed) return
    const ids = selected.map((row) => row.id)
    void confirm({
      title: C.acknowledgeExternalTitle(ids.length),
      content: C.acknowledgeScope(selected.filter((r) => !r.serviceName).length),
      okText: C.acknowledgeExternal,
      onOk: () => acknowledge.mutateAsync(ids),
    })
  }
  const source = (e: InventoryExternalEvent) => {
    const text = labelOf(C.externalSource, e.sourceKind, 'delivery.externalSource')
    let path = ''
    if (e.stackId && canDeploy) path = deploymentRecordHref(env, 'stack', e.stackId)
    else if (e.sourceKind === 'release' && e.runId && canDeploy)
      path = deploymentRecordHref(env, 'release', e.runId)
    else if (
      (e.sourceKind === 'ops_job' ||
        e.sourceKind === 'deploy_stack' ||
        e.sourceKind === 'delivery_remove') &&
      e.runId &&
      perms.has('ops.record:read')
    )
      path = envHref(env, `ops/runs/${enc(e.runId)}`)
    return path ? <NameLink to={path}>{text}</NameLink> : text
  }
  const columns: Column<InventoryExternalEvent>[] = [
    { key: 'src', title: C.eventSource, width: 108, render: (_, r) => source(r) },
    {
      key: 'scope',
      title: C.eventScope,
      width: 100,
      ellipsis: true,
      render: (_, r) => r.serviceName || C.hostWide,
    },
    {
      key: 'summary',
      title: C.eventSummary,
      render: (_, r) => <span className="break-words">{r.summary || blank}</span>,
    },
    { key: 'by', title: C.eventActor, width: 102, render: (_, r) => <Person name={r.actor} /> },
    { key: 'at', title: C.eventAt, width: TIME_WIDTH, render: (_, r) => <Time value={r.at} /> },
  ]
  if (reviewed)
    columns.push(
      {
        key: 'reviewer',
        title: C.eventReviewer,
        width: 100,
        render: (_, r) => <Person name={r.acknowledgedBy} />,
      },
      {
        key: 'reviewedAt',
        title: C.eventReviewedAt,
        width: TIME_WIDTH,
        render: (_, r) => <Time value={r.acknowledgedAt} />,
      },
    )
  return (
    <FormDrawer
      open
      readOnly
      size={960}
      title={C.instanceTitle(entry.serviceName, formatTarget(entry, entry.serviceName))}
      onClose={close}
      onSubmit={close}
    >
      <div className="flex flex-col gap-3">
        <Evidence
          env={env}
          entry={entry}
          canDeploy={canDeploy}
          canReadConfig={perms.has('config.file:read')}
        />
        <SectionTitle>{C.instanceCols.external}</SectionTitle>
        <p className="text-muted-foreground">{C.eventHint}</p>
        <DataTable<InventoryExternalEvent>
          variant="inset"
          rowKey={(r) => r.id}
          columns={columns}
          data={rows}
          query={changes}
          selection={
            canExec && !reviewed
              ? {
                  selected: selected.map((row) => row.id),
                  onChange: setChecked,
                  actions: [
                    {
                      key: 'review',
                      label: C.acknowledgeExternal,
                      onClick: review,
                      disabled: changes.isFetching || acknowledge.isPending,
                    },
                  ],
                }
              : undefined
          }
          toolbar={{
            tools: (
              <Segmented
                aria-label={C.instanceCols.external}
                value={state}
                options={[
                  { value: 'pending', label: C.pending },
                  { value: 'reviewed', label: C.reviewed },
                ]}
                onChange={(v) => {
                  setChecked([])
                  setReviewed(v === 'reviewed')
                  setPaging({ ...paging, page: 1 })
                }}
              />
            ),
            onRefresh: () => void changes.refetch(),
            updatedAt: changes.dataUpdatedAt,
            refreshing: changes.isFetching,
          }}
          total={changes.data?.total}
          page={paging.page}
          pageSize={paging.pageSize}
          onPageChange={(page, pageSize) => {
            setChecked([])
            setPaging({ page, pageSize })
          }}
          noFoot={!changes.isSuccess}
          empty={{ title: reviewed ? C.emptyReviewed : C.emptyPending }}
        />
      </div>
    </FormDrawer>
  )
}
