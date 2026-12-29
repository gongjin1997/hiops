import type { DeliveryProjectItem } from '@/api/schema'
// 交付工程（页面设计「交付工程」，列表模式）：一张填满的列表卡片。已验收的交付在“交付台账”菜单里。
import { useEffect, useMemo, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { hueOf } from '@/lib/kind'
import { useNavigate } from '@/lib/router'

import { Plus } from 'lucide-react'
import { msg } from '@/i18n'
import { usePermissions } from '@/lib/auth'
import { envHref, useRequiredEnvId } from '@/lib/env'
import { useListState, localPage } from '@/lib/list'
import { useAction } from '@/lib/query/action'
import { isApiError } from '@/lib/request/errors'
import { enc } from '@/lib/request/client'
import { acceptanceReportUrl, deliveryKeys, executeProjectAction, useProjects } from '../api'
import {
  inProgress,
  projectStageLabel,
  projectStageProgress,
  useScenarios,
} from '@/lib/overview/projects'
import summary from '@/lib/overview/summary.json'
import { labelOf, statusOptions } from '@/lib/status'
import { projectAllows } from '../util'
import {
  Button,
  type Column,
  DataTable,
  Mono,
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
  const navigate = useNavigate()
  const perms = usePermissions(env)
  const canWrite = perms.has('delivery.project:write')
  const canExec = perms.has('delivery.project:execute')
  const list = useListState({ filterKeys: ['scenario', 'status'] })

  const [abandonTarget, setAbandonTarget] = useState<DeliveryProjectItem | null>(null)

  const projects = useProjects(env)
  const scenarios = useScenarios(env)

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

  const current = abandonTarget && projects.data?.find((p) => p.id === abandonTarget.id)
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

  const filteredProjects = useMemo(() => {
    const kw = list.q.trim().toLowerCase()
    return (projects.error ? [] : (projects.data ?? [])).filter((p) => {
      if (list.filters.scenario && p.scenario !== list.filters.scenario) return false
      if (
        list.filters.status === 'in_progress'
          ? !inProgress(p.status)
          : list.filters.status && p.status !== list.filters.status
      )
        return false
      if (!kw) return true
      return (
        p.name.toLowerCase().includes(kw) ||
        p.product.toLowerCase().includes(kw) ||
        (p.targetVersion ?? '').toLowerCase().includes(kw)
      )
    })
  }, [projects.data, projects.error, list.q, list.filters])

  const scenarioOptions = Object.entries(D.scenario).map(([value, label]) => ({ value, label }))
  const projectStatuses = [
    { value: 'in_progress', label: summary.active },
    ...statusOptions('project'),
  ]

  const projectCols: Column<DeliveryProjectItem>[] = [
    {
      key: 'name',
      title: L.cols.name,
      render: (_, r) => (
        <NameLink to={envHref(env, `delivery/projects/${enc(r.id)}`)}>{r.name}</NameLink>
      ),
    },
    {
      key: 'product',
      title: L.cols.product,
      width: 120,
      showFrom: 1280,
      dataIndex: 'product',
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
      render: (_, r) => (r.targetVersion ? <Mono>{r.targetVersion}</Mono> : msg.common.empty),
    },
    {
      key: 'stage',
      title: L.cols.stage,
      width: 168,
      render: (_, r) => {
        const prog = projectStageProgress(r)
        const steps = scenarios.data?.find((sc) => sc.code === r.scenario)?.steps
        return (
          <StageBar
            total={prog.total}
            done={prog.done}
            failed={prog.failed}
            allOk={prog.allOk}
            stage={projectStageLabel(steps, r.currentStep, r.status)}
          />
        )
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
    <Panel padding="none">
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
          actions: canWrite ? (
            <Button onClick={() => navigate(envHref(env, 'delivery/projects/new'))}>
              <Plus />
              {L.newProject}
            </Button>
          ) : undefined,
        }}
        variant="bare"
        columns={projectCols}
        {...localPage(list, projects.error || !projects.data ? undefined : filteredProjects)}
        rowKey={(r) => r.id}
        query={projects}
        empty={list.filtered ? { title: L.noMatch } : { title: L.empty, description: L.emptyDesc }}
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
