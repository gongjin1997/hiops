// 运维总览（页面设计「运维总览」，总览模式）：四张统计卡 + 左宽右窄两列（待我处理、最近工程与部署 / 近 14 天趋势、节点健康蜂窝图）。
import { useMemo, useState } from 'react'
import { Link, useNavigate } from '@/lib/router'

import { ClipboardCheck } from 'lucide-react'
import { msg } from '@/i18n'
import { MiniBars } from '@/domain/Chart/MiniCharts'
import { HexGrid, HexLegend, hexSizeFor } from '@/domain/Hex/HexGrid'
import { RecentCard } from '../RecentCard'
import { AttentionCard, AttentionTile, useAttention } from '../AttentionCard'
import { useMe, usePermissions, useNavigation } from '@/lib/auth'
import { envHref, useRequiredEnvId } from '@/lib/env'
import { formatNumber } from '@/lib/format'
import { hueOf } from '@/lib/kind'
import { useMedia } from '@/lib/compat/useMedia'
import { enc } from '@/lib/request/client'
import {
  inProgress,
  projectStageLabel,
  projectStageProgress,
  recentProjects,
  useProjectIndex,
  useScenarios,
} from '@/lib/overview/projects'
import { summarize, useHealth, labels } from '@/lib/overview/health'
import { useHosts } from '@/lib/query/hosts'
import type { DeliveryProjectItem } from '@/api/schema'
import L from '@/lib/overview/summary.json'
import {
  dayLink,
  executionTrend,
  failedTile,
  useExecutionOverview,
} from '@/lib/executions/overview'
import s from '../home.module.css'
import {
  Button,
  type Column,
  DataTable,
  EmptyState,
  ErrorState,
  ForbiddenState,
  Hint,
  Loading,
  NameLink,
  PageLoading,
  Panel,
  PanelColumn,
  PanelRow,
  RefreshButton,
  StageBar,
  StatRow,
  StatTile,
  Status,
  Tag,
  Time,
  TIME_WIDTH,
  Trend,
} from '@/kit'

const H = msg.home

export function HomePage() {
  const env = useRequiredEnvId()
  const nav = useNavigation(env)
  const me = useMe()
  const envMatched = nav.data?.environmentId === env
  if (me.isLoading || (nav.isFetching && !envMatched)) return <PageLoading />
  const envPerms =
    nav.data?.envPermissions ?? nav.data?.permissions?.filter((p) => !p.startsWith('system.')) ?? []
  const canReadEnv = envPerms.some((p) => p.endsWith(':read'))
  if (nav.error || me.error || !me.data?.user?.id || !nav.data || !envMatched || !canReadEnv)
    return <ForbiddenState />
  const actor = me.data.user.id
  const scope = JSON.stringify([env, actor, me.data.user.subjectType, nav.data.permissions])
  return <Summary key={scope} env={env} actor={actor} scope={scope} />
}

function Summary({ env, actor, scope }: { env: string; actor: string; scope: string }) {
  const navigate = useNavigate()
  const perms = usePermissions(env)
  const narrowProjects = useMedia('(max-width: 1359px)')
  const [hiddenStates, setHiddenStates] = useState<string[]>([])

  const canObserve = perms.has('observe.metric:read')
  const canDelivery = perms.has('delivery.project:read')
  const canDeliveryWrite = perms.has('delivery.project:write')
  const canHosts = perms.has('cmdb.asset:read')
  const canHostsWrite = perms.has('cmdb.asset:write')
  const canExecRead = perms.has('ops.record:read')
  const overview = useExecutionOverview(env, canObserve, scope)
  const projects = useProjectIndex(env, [env, 'delivery', 'projects'])
  const scenarios = useScenarios(env, canDelivery)
  const hosts = useHosts(env, canHosts)
  // 退役的主机不算在健康状态里
  const list = useMemo(
    () =>
      canHosts && !hosts.error
        ? hosts.data?.filter((h) => h.lifecycleStatus !== 'retired')
        : undefined,
    [canHosts, hosts.error, hosts.data],
  )
  const health = useHealth(env, list)
  const attention = useAttention(env, actor, perms, overview)
  const trend = executionTrend(canObserve && !overview.error ? overview.data?.days : undefined)
  const rows = canDelivery && !projects.error ? projects.data : undefined
  const recentRows = rows ? recentProjects(rows, 8) : undefined
  const active = rows?.filter((p) => inProgress(p.status)).length
  const stopped = rows?.filter((p) => p.status === 'stopped').length
  const hexSummary = summarize(list ?? [], health.classify)
  const { abnormal, counts, total } = hexSummary
  const ready = list && !health.loading && !hosts.isFetching
  const partial = counts.unknown > 0
  const refresh = () => {
    void hosts.refetch()
    health.refresh()
  }
  const projectCols: Column<DeliveryProjectItem>[] = [
    {
      key: 'name',
      title: H.projects.cols.name,
      render: (_, r) => (
        <NameLink to={envHref(env, `delivery/projects/${enc(r.id)}`)}>{r.name}</NameLink>
      ),
    },
    // 窄屏收起场景：工程名里通常已写明，把宽度让给名称
    ...(narrowProjects
      ? []
      : [
          {
            key: 'scenario',
            title: H.projects.cols.scenario,
            width: 96,
            render: (_: unknown, r: DeliveryProjectItem) => (
              <Tag hue={hueOf('action', r.scenario)}>{r.scenarioLabel || r.scenario}</Tag>
            ),
          },
        ]),
    {
      key: 'stage',
      title: H.projects.cols.stage,
      width: 144,
      render: (_, r) => {
        const steps = scenarios.data?.find((sc) => sc.code === r.scenario)?.steps
        return (
          <StageBar
            {...projectStageProgress(r)}
            stage={projectStageLabel(steps, r.currentStep, r.status)}
          />
        )
      },
    },
    {
      key: 'status',
      title: H.projects.cols.status,
      width: narrowProjects ? 100 : 108,
      render: (_, r) => <Status domain="project" value={r.status} />,
    },
    // 总览只看“最近”：今天、昨天写相对时间，更早回退完整时间且采用底座 TIME_WIDTH 防截断，悬停看完整时间
    {
      key: 'updated',
      title: H.projects.cols.updatedAt,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.updatedAt} relative />,
    },
  ]

  const toggleHexState = (st: string) =>
    setHiddenStates((prev) => (prev.includes(st) ? prev.filter((x) => x !== st) : [...prev, st]))

  return (
    <>
      <StatRow area>
        <StatTile
          label={H.stats.runningProjects}
          value={active === undefined ? msg.common.empty : formatNumber(active)}
          unit={H.stats.unitProject}
          sub={
            rows
              ? `${L.stopped} ${stopped} · ${H.stats.projectsSub(rows.length)}`
              : canDelivery && projects.error
                ? L.failed
                : msg.common.empty
          }
          to={canDelivery ? envHref(env, 'delivery/projects?status=in_progress') : undefined}
        />
        <AttentionTile model={attention} />
        <StatTile
          {...failedTile(env, trend, canExecRead)}
          sub={
            trend.delta !== undefined ? (
              <Trend bad={trend.delta > 0}>{msg.home.stats.failedCompare(trend.delta)}</Trend>
            ) : (
              msg.common.empty
            )
          }
        />
        <StatTile
          label={H.stats.abnormalHosts}
          value={ready && (abnormal || !partial) ? formatNumber(abnormal) : msg.common.empty}
          unit={H.stats.unitHost}
          sub={
            ready ? (
              partial ? (
                `${L.confirmed} ${abnormal} · ${L.missing} ${counts.unknown} · ${L.total} ${total} ${H.stats.unitHost}`
              ) : (
                <Trend bad={abnormal > 0}>{H.stats.hostsSub(counts.err, counts.warn, total)}</Trend>
              )
            ) : canHosts && hosts.error ? (
              L.failed
            ) : (
              msg.common.empty
            )
          }
          to={canHosts ? envHref(env, 'assets/hosts?view=hex&health=abnormal') : undefined}
        />
      </StatRow>

      <PanelRow>
        <PanelColumn grow={17}>
          <AttentionCard key={attention.scope} model={attention} />

          <RecentCard
            env={env}
            actor={actor}
            canDelivery={canDelivery}
            refresh={
              <RefreshButton
                onRefresh={() => void projects.refetch()}
                refreshing={projects.isFetching}
              />
            }
          >
            {!canDelivery ? (
              <ForbiddenState />
            ) : (
              <DataTable<DeliveryProjectItem>
                variant="bare"
                noFoot
                rowKey={(r) => r.id}
                columns={projectCols}
                // 1200 宽时左栏内宽 572，1366 时 677：名称列至少留 132，其余列固定，不横滚
                flexMinWidth={132}
                data={recentRows}
                query={projects}
                empty={{
                  compact: true,
                  title: H.projects.emptyTitle,
                  description: H.projects.emptyDesc,
                  action: canDeliveryWrite ? (
                    <Button
                      size="sm"
                      onClick={() => navigate(envHref(env, 'delivery/projects/new'))}
                    >
                      <ClipboardCheck aria-hidden />
                      {H.projects.create}
                    </Button>
                  ) : undefined,
                }}
              />
            )}
          </RecentCard>
        </PanelColumn>

        <PanelColumn grow={10}>
          <Panel
            height="auto"
            title={H.trend.title}
            extra={
              trend.total > 0 &&
              trend.done !== undefined && (
                <span className="text-muted-foreground">
                  {H.trend.summary(trend.total, trend.done)}
                </span>
              )
            }
          >
            {!canObserve ? (
              <ForbiddenState compact />
            ) : overview.isLoading ? (
              <Loading rows={2} title={false} />
            ) : overview.error ? (
              <ErrorState compact error={overview.error} onRetry={() => void overview.refetch()} />
            ) : !trend.days.length ? (
              <EmptyState compact title={msg.common.chartEmpty} />
            ) : !trend.total ? (
              <EmptyState compact title={msg.home.trend.emptyTitle} />
            ) : (
              <div className="relative -mx-2">
                <MiniBars
                  values={trend.days}
                  label={H.trend.aria}
                  legend={[H.trend.failed, H.trend.others]}
                  startLabel={trend.days[0]?.day.slice(5)}
                  endLabel={trend.days.at(-1)?.day.slice(5)}
                />
                {canExecRead && (
                  <div className={s.dayLinks}>
                    {trend.days.map((day) => {
                      if (!day.total) return <span key={day.day} />
                      const link = dayLink(env, day)
                      return <Link key={day.day} {...link} title={link['aria-label']} />
                    })}
                  </div>
                )}
              </div>
            )}
          </Panel>

          <Panel
            title={H.nodes.title}
            subtitle={
              ready && hexSummary.total > 0
                ? H.nodes.sub(formatNumber(hexSummary.total))
                : undefined
            }
            extra={
              canHosts && (
                <div className="flex flex-wrap items-center gap-2">
                  <RefreshButton
                    onRefresh={refresh}
                    refreshing={hosts.isFetching || health.loading}
                  />
                  <Link
                    to={envHref(env, 'assets/hosts?view=hex')}
                    className="underline decoration-foreground/30 underline-offset-4 hover:decoration-foreground"
                  >
                    {H.nodes.viewAll}
                  </Link>
                </div>
              )
            }
          >
            {!canHosts ? (
              <ForbiddenState />
            ) : hosts.error ? (
              <ErrorState error={hosts.error} onRetry={refresh} />
            ) : !ready ? (
              <Loading />
            ) : hexSummary.total === 0 ? (
              <EmptyState
                title={H.nodes.emptyTitle}
                description={H.nodes.emptyDesc}
                action={
                  canHostsWrite ? (
                    <Button onClick={() => navigate(envHref(env, 'assets/hosts'))}>
                      {H.nodes.addHost}
                    </Button>
                  ) : undefined
                }
              />
            ) : (
              <div className="flex flex-col gap-3">
                <HexLegend
                  mode="node"
                  counts={hexSummary.counts}
                  hidden={hiddenStates}
                  onToggle={toggleHexState}
                  labels={labels}
                />
                {health.hint && <Hint>{health.hint}</Hint>}
                <HexGrid
                  mode="node"
                  groups={hexSummary.groups}
                  labels={labels}
                  hidden={hiddenStates}
                  layoutKey="module"
                  size={Math.min(20, hexSizeFor(hexSummary.total))}
                  hint={H.nodes.hint}
                  badLabel={H.nodes.badLabel}
                  warnLabel={H.nodes.warnLabel}
                  ariaLabel={H.nodes.aria}
                  onOpen={(item) => navigate(envHref(env, `assets/hosts/${enc(item.id)}`))}
                />
              </div>
            )}
          </Panel>
        </PanelColumn>
      </PanelRow>
    </>
  )
}
