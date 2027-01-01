import { useSectionPanel } from '@/lib/env/useSectionPanel'
import type { DeliveryProjectItem } from '@/api/schema'
// 交付工程（页面设计「交付工程」，列表模式）：一张填满的列表卡片。验收报告在交付台账中汇总。
import { useEffect, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { hueOf } from '@/lib/kind'
import { projectEntry } from '@/domain/Project/projectEntry'

import { msg } from '@/i18n'
import { projectStageProgress } from '@/lib/overview/projectStage'
import { usePermissions } from '@/lib/auth'
import { envHref, useRequiredEnvId } from '@/lib/env'
import { useListState, useLastPage } from '@/lib/list'
import { useAction } from '@/lib/query/action'
import { isApiError } from '@/lib/request/errors'
import { enc } from '@/lib/request/client'
import { acceptanceReportUrl, deliveryKeys, executeProjectAction } from '../api'
import { useProjects } from '@/lib/overview/projects'
import summary from '@/lib/overview/summary.json'
import { labelOf, statusOptions } from '@/lib/status'
import { ProductName } from '../sections/ProductName'
import { projectAllows } from '../util'
import {
  type Column,
  DataTable,
  Digits,
  NameLink,
  Panel,
  Person,
  ReasonModal,
  RowActions,
  StageBar,
  Status,
  Tag,
  Time,
  TIME_WIDTH,
  toast,
} from '@/kit'

// 1280 宽下默认的列放得下（DESIGN.md「表格」）：名称列不写宽度，拿余下的宽度；创建人默认隐藏，需要时在列设置里打开

const D = msg.delivery
const L = D.list

export function ProjectsPage() {
  const env = useRequiredEnvId()
  const panel = useSectionPanel(env, 'delivery.projects', 'projects')
  const perms = usePermissions(env)
  const entry = projectEntry(env, perms)
  const canExec = perms.has('delivery.project:execute')
  const list = useListState({ filterKeys: ['scenario', 'status'] })

  const [abandonTarget, setAbandonTarget] = useState<DeliveryProjectItem | null>(null)

  const projects = useProjects(env, list)
  useLastPage(list, projects.data?.total)

  const client = useQueryClient()
  const abandon = useAction(
    ({ project, reason }: { project: DeliveryProjectItem; reason: string }) =>
      executeProjectAction(project.envId, project.id, 'abandon', {
        reason,
        expectedProjectUpdatedAt: project.updatedAt,
      }),
    {
      invalidate: (_, { project }) => [
        deliveryKeys.projects(project.envId),
        deliveryKeys.project(project.envId, project.id),
      ],
      success: L.abandoned,
      onSuccess: () => setAbandonTarget(null),
    },
  )

  const current = abandonTarget && projects.data?.items.find((p) => p.id === abandonTarget.id)
  const canConfirm = !!(
    abandonTarget &&
    current &&
    !projects.error &&
    canExec &&
    env === abandonTarget.envId &&
    current.updatedAt === abandonTarget.updatedAt &&
    projectAllows(current, 'abandon')
  )
  useEffect(() => {
    if (abandonTarget && !canConfirm && !abandon.isPending) {
      setAbandonTarget(null)
      void toast.info(L.abandonExpired)
    }
  }, [abandonTarget, canConfirm, abandon.isPending])

  const scenarioOptions = Object.entries(D.scenario).map(([value, label]) => ({ value, label }))
  const projectStatuses = [
    { value: 'in_progress', label: summary.active },
    ...statusOptions('project'),
  ]

  const projectCols: Column<DeliveryProjectItem>[] = [
    {
      key: 'name',
      sort: 'name',
      title: L.cols.name,
      render: (_, r) => (
        <NameLink to={envHref(env, `delivery/projects/${enc(r.id)}`)}>{r.name}</NameLink>
      ),
    },
    {
      key: 'product',
      title: L.cols.product,
      width: 144,
      maxWidth: 220,
      showFrom: 1180,
      render: (_, r) => <ProductName name={r.productName} code={r.product} />,
    },
    {
      key: 'scenario',
      title: L.cols.scenario,
      width: 96,
      render: (_, r) => (
        <Tag hue={hueOf('action', r.scenario)}>
          {D.scenario[r.scenario] ??
            r.scenarioLabel ??
            labelOf(D.scenario, r.scenario, 'delivery.scenario')}
        </Tag>
      ),
    },
    {
      key: 'ver',
      title: L.cols.version,
      width: 112,
      render: (_, r) => (r.targetVersion ? <Digits>{r.targetVersion}</Digits> : msg.common.empty),
    },
    {
      key: 'stage',
      title: L.cols.stage,
      width: 168,
      render: (_, r) => {
        const progress = projectStageProgress(r)
        return progress ? <StageBar {...progress} /> : msg.common.empty
      },
    },
    {
      key: 'status',
      title: L.cols.status,
      width: 96,
      render: (_, r) => <Status domain="project" value={r.status} />,
    },
    {
      key: 'creator',
      title: L.cols.creator,
      width: 120,
      showFrom: 1160,
      render: (_, r) => <Person name={r.createdBy} />,
    },
    {
      key: 'at',
      sort: '-createdAt',
      title: L.cols.createdAt,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.createdAt} />,
    },
    {
      key: 'ops',
      title: L.cols.actions,
      width: 116,
      render: (_, r) => (
        <RowActions
          actions={[
            r.acceptanceReportId
              ? {
                  key: 'rpt',
                  label: L.exportReport,
                  onClick: () =>
                    window.open(
                      acceptanceReportUrl(env, r.id, 'pdf'),
                      '_blank',
                      'noopener,noreferrer',
                    ),
                }
              : false,
            canExec && projectAllows(r, 'abandon')
              ? {
                  key: 'abandon',
                  label: L.abandon,
                  danger: true,
                  onClick: () => setAbandonTarget(r),
                }
              : false,
          ]}
        />
      ),
    },
  ]

  return (
    <Panel padding="none" {...panel}>
      <DataTable<DeliveryProjectItem>
        id="delivery.projects"
        toolbar={{
          search: { value: list.q, onChange: list.setQ, placeholder: L.search },
          filters: [
            {
              key: 'scenario',
              label: L.scenario,
              value: list.filters.scenario,
              onChange: (v) => list.setFilter('scenario', v),
              options: scenarioOptions,
            },
            {
              key: 'status',
              label: L.status,
              value: list.filters.status,
              onChange: (v) => list.setFilter('status', v),
              options: projectStatuses,
            },
          ],
          filtered: list.filtered,
          onReset: list.reset,
          updatedAt: projects.dataUpdatedAt,
          onRefresh: () => void projects.refetch(),
          refreshing: projects.isFetching,
          create: entry.create,
        }}
        variant="bare"
        columns={projectCols}
        data={projects.isError ? undefined : projects.data?.items}
        total={projects.data?.total}
        page={list.page}
        pageSize={list.pageSize}
        onPageChange={list.setPage}
        sort={{ ...list.sorting, initial: '-createdAt' }}
        noFoot={!projects.isSuccess}
        rowKey={(r) => r.id}
        query={projects}
        noMatch={list.filtered && { title: L.noMatch, onClear: list.reset }}
        empty={{ title: entry.title, description: entry.description, action: entry.prepare }}
      />
      <ReasonModal
        open={canConfirm || (abandon.isPending && abandonTarget !== null)}
        title={abandonTarget ? L.abandonTitle(abandonTarget.name) : ''}
        label={L.abandonReason}
        submitText={L.abandon}
        danger
        submitting={abandon.isPending}
        onClose={() => {
          if (!abandon.isPending) setAbandonTarget(null)
        }}
        onSubmit={(reason) => {
          if (!canConfirm || !abandonTarget || abandon.isPending) return
          abandon.mutate(
            { project: abandonTarget, reason },
            {
              onError: (error) => {
                if (!isApiError(error) || error.status !== 409) return
                setAbandonTarget(null)
                void client.invalidateQueries({ queryKey: deliveryKeys.projects(env) })
                void client.invalidateQueries({
                  queryKey: deliveryKeys.project(env, abandonTarget.id),
                })
              },
            },
          )
        }}
      >
        <p>{L.abandonBody}</p>
      </ReasonModal>
    </Panel>
  )
}
