// 运维总览（docs/design/页面设计.md 7.2，P8）：四张统计卡 + 左宽右窄两列（待我处理、最近工程与部署 / 近 14 天趋势、节点健康蜂窝图）。
import { useState } from "react";
import { Link, useNavigate } from "react-router";
import { Button, Flex, Skeleton, Typography } from "antd";
import { ClipboardCheck } from "lucide-react";
import { msg } from "@/i18n";
import { MiniBars } from "@/components/Chart/MiniCharts";
import { HexGrid, HexLegend, hexSizeFor } from "@/components/Hex/HexGrid";
import { RecentCard } from "../RecentCard";
import { AttentionCard, AttentionTile, useAttention } from "../AttentionCard";
import { useMe, usePermissions, useNavigation } from "@/lib/auth";
import { envHref, useRequiredEnvId } from "@/lib/env";
import { formatNumber } from "@/lib/format";
import { useMedia } from "@/lib/compat/useMedia";
import { enc } from "@/lib/request/client";
import { inProgress, useProjectIndex } from "@/lib/overview/projects";
import { summarize, useHealth, labels, PendingHealth } from "@/lib/overview/health";
import { useHomeHosts, type HomeProject } from "../api";
import L from "@/lib/overview/summary.json";
import { dayLink, executionTrend, failedTile, useExecutionOverview } from "@/lib/executions/overview";
import s from "../home.module.css";
import { type Column, DataTable, EmptyState, ErrorState, ForbiddenState, Hint, NameLink, PageLoading, Panel, PanelColumn, PanelRow, RefreshButton, StageBar, StatRow, StatTile, Status, Time, TIME_WIDTH, Trend } from "@/foundation";

const H = msg.home;

function projectStageDone(p: HomeProject): { done: number; failed: boolean; allOk: boolean } {
  const total = Math.max(1, p.stageCount || 4);
  if (p.status === "accepted") return { done: total, failed: false, allOk: true };
  if (p.status === "pending_acceptance") return { done: Math.max(1, total - 1), failed: false, allOk: false };
  if (p.status === "verifying") return { done: Math.max(1, total - 2), failed: false, allOk: false };
  if (p.status === "running") return { done: Math.max(1, Math.floor(total / 2)), failed: false, allOk: false };
  if (p.status === "failed") return { done: 1, failed: true, allOk: false };
  return { done: 0, failed: false, allOk: false };
}

export function HomePage() {
  const env = useRequiredEnvId();
  const nav = useNavigation(env);
  const me = useMe();
  const envMatched = nav.data?.environmentId === env;
  if (me.isLoading || (nav.isFetching && !envMatched)) return <PageLoading />;
  const envPerms = nav.data?.envPermissions ?? nav.data?.permissions?.filter((p) => !p.startsWith("system.")) ?? [];
  const canReadEnv = envPerms.some((p) => p.endsWith(":read"));
  if (nav.error || me.error || !me.data?.user?.id || !nav.data || !envMatched || !canReadEnv) return <ForbiddenState />;
  const actor = me.data.user.id;
  const scope = JSON.stringify([env, actor, me.data.user.subjectType, nav.data.permissions]);
  return <Summary key={scope} env={env} actor={actor} scope={scope} />;
}

function Summary({ env, actor, scope }: { env: string; actor: string; scope: string }) {
  const navigate = useNavigate();
  const perms = usePermissions(env);
  const narrowProjects = useMedia("(max-width: 1359px)");
  const [hiddenStates, setHiddenStates] = useState<string[]>([]);

  const canObserve = perms.has("observe.metric:read");
  const canDelivery = perms.has("delivery.project:read");
  const canDeliveryWrite = perms.has("delivery.project:write");
  const canHosts = perms.has("cmdb.asset:read");
  const canHostsWrite = perms.has("cmdb.asset:write");
  const canExecRead = perms.has("ops.record:read");
  const overview = useExecutionOverview(env, canObserve);
  const projects = useProjectIndex<HomeProject>(env, [env, "delivery", "projects"]);
  const hosts = useHomeHosts(env, canHosts, scope);
  const list = canHosts && !hosts.error ? hosts.data : undefined;
  const health = useHealth(env, list);
  const attention = useAttention(env, actor, perms, health.incidents);
  const trend = executionTrend(canObserve && !overview.error ? overview.data?.days : undefined);
  const rows = canDelivery && !projects.error ? projects.data : undefined;
  const active = rows?.filter(p => inProgress(p.status)).length;
  const stopped = rows?.filter(p => p.status === "stopped").length;
  const hexSummary = summarize(list ?? [], health.classify);
  const { abnormal, counts, total } = hexSummary;
  const ready = list && !health.loading && !hosts.isFetching;
  const partial = counts.unknown > 0 || total >= 9999;
  const refresh = () => { void hosts.refetch(); health.refresh(); };
  const projectCols: Column<HomeProject>[] = [
    {
      key: "name",
      title: H.projects.cols.name,
      // 1280 宽下左栏内宽约 635，收窄首列最小宽以保留五列完整与无横滚；1366 及以上交由首列弹性占满余宽
      ...(narrowProjects ? { width: 128 } : {}),
      render: (_, r) => <NameLink to={envHref(env, `delivery/projects/${enc(r.id)}`)}>{r.name}</NameLink>,
    },
    { key: "scenario", title: H.projects.cols.scenario, width: 82, render: (_, r) => r.scenarioLabel || r.scenario },
    {
      key: "stage",
      title: H.projects.cols.stage,
      width: 112,
      render: (_, r) => {
        const st = projectStageDone(r);
        return <StageBar total={Math.max(1, r.stageCount || 4)} done={st.done} failed={st.failed} allOk={st.allOk} />;
      },
    },
    {
      key: "status",
      title: H.projects.cols.status,
      width: 94,
      render: (_, r) => <Status domain="project" value={r.status} />,
    },
    // 总览只看“最近”：今天、昨天写相对时间，更早回退完整时间且采用底座 TIME_WIDTH 防截断，悬停看完整时间
    { key: "updated", title: H.projects.cols.updatedAt, width: TIME_WIDTH, render: (_, r) => <Time value={r.updatedAt} relative /> },
  ];

  const toggleHexState = (st: string) =>
    setHiddenStates((prev) => (prev.includes(st) ? prev.filter((x) => x !== st) : [...prev, st]));

  return (
    <>
      <StatRow>
        <StatTile
          label={H.stats.runningProjects}
          value={active === undefined ? msg.common.empty : formatNumber(active)}
          unit={H.stats.unitProject}
          sub={rows ? `${L.stopped} ${stopped} · ${H.stats.projectsSub(rows.length)}` :
            canDelivery && projects.error ? L.failed : msg.common.empty}
          to={canDelivery ? envHref(env, "delivery/projects?status=in_progress") : undefined}
        />
        <AttentionTile model={attention} />
        <StatTile
          {...failedTile(env, trend, canExecRead)}
          sub={trend.delta !== undefined
            ? <Trend bad={trend.delta > 0}>{msg.home.stats.failedCompare(trend.delta)}</Trend>
            : msg.common.empty}
        />
        <StatTile
          label={H.stats.abnormalHosts}
          value={ready && (abnormal || !partial) ? formatNumber(abnormal) : msg.common.empty}
          unit={H.stats.unitHost}
          sub={ready ? (partial ? `${L.confirmed} ${abnormal} · ${L.missing} ${counts.unknown} · ${L.total} ${total} ${H.stats.unitHost}` :
            <Trend bad={abnormal > 0}>{H.stats.hostsSub(counts.err, counts.warn, total)}</Trend>) :
            canHosts && hosts.error ? L.failed : msg.common.empty}
          to={canHosts ? envHref(env, "assets/hosts?view=hex&health=abnormal") : undefined}
        />
      </StatRow>

      <PanelRow>
        <PanelColumn grow={17}>
          <AttentionCard key={attention.scope} model={attention} />

          <RecentCard env={env} actor={actor} canDelivery={canDelivery}
            refresh={<RefreshButton onRefresh={() => void projects.refetch()} refreshing={projects.isFetching} />}>
            {!canDelivery ? <ForbiddenState /> : (
            <DataTable<HomeProject>
              variant="bare"
              noFoot
              rowKey={(r) => r.id}
              columns={projectCols}
              data={rows?.slice(0, 8)}
              query={projects}
              empty={{
                title: H.projects.emptyTitle,
                description: H.projects.emptyDesc,
                action: canDeliveryWrite ? (
                  <Button type="primary" icon={<ClipboardCheck size={14} aria-hidden />} onClick={() => navigate(envHref(env, "delivery/projects/new"))}>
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
              trend.total > 0 && trend.done !== undefined && (
                <Typography.Text type="secondary">{H.trend.summary(trend.total, trend.done)}</Typography.Text>
              )
            }
          >
            {!canObserve ? <ForbiddenState compact /> :
              overview.isLoading ? <Skeleton active title={false} paragraph={{ rows: 2 }} /> :
              overview.error ? <ErrorState compact error={overview.error} onRetry={() => void overview.refetch()} /> :
              !trend.days.length ? <EmptyState compact title={msg.common.chartEmpty} /> :
              !trend.total ? <EmptyState compact title={msg.home.trend.emptyTitle} /> : (
              <div className={s.bars}>
                <MiniBars
                  values={trend.days.map((d) => d.total)}
                  label={H.trend.aria}
                  startLabel={trend.days[0]?.day.slice(5)}
                  endLabel={trend.days.at(-1)?.day.slice(5)}
                />
                {canExecRead && (
                  <div className={s.dayLinks}>
                    {trend.days.map((day) => {
                      if (!day.total) return <span key={day.day} />;
                      const link = dayLink(env, day);
                      return <Link key={day.day} {...link} title={link["aria-label"]} />;
                    })}
                  </div>
                )}
              </div>
            )}
          </Panel>

          <Panel
            title={H.nodes.title}
            subtitle={ready && hexSummary.total > 0 ? H.nodes.sub(hexSummary.total) : undefined}
            extra={
              canHosts && (
                <Flex gap={8} wrap align="center">
                  <RefreshButton onRefresh={refresh} refreshing={hosts.isFetching || health.loading} />
                  <Link to={envHref(env, "assets/hosts?view=hex")} className="hi-link">{H.nodes.viewAll}</Link>
                </Flex>
              )
            }
          >
            {!canHosts ? <ForbiddenState /> :
              hosts.error ? <ErrorState error={hosts.error} onRetry={refresh} /> :
              !ready ? <Skeleton active /> :
              hexSummary.total === 0 ? (
                <EmptyState
                  title={H.nodes.emptyTitle}
                  description={H.nodes.emptyDesc}
                  action={
                    canHostsWrite ? (
                      <Button type="primary" onClick={() => navigate(envHref(env, "assets/hosts"))}>
                        {H.nodes.addHost}
                      </Button>
                    ) : undefined
                  }
                />
              ) : (
                <Flex vertical gap={12}>
                  <HexLegend
                    mode="node"
                    counts={hexSummary.counts}
                    hidden={hiddenStates}
                    onToggle={toggleHexState}
                    labels={labels}
                  />
                  <PendingHealth count={counts.unknown} hidden={hiddenStates.includes("unknown")} toggle={() => toggleHexState("unknown")} />
                  {health.hint && <Hint>{health.hint}</Hint>}
                  <HexGrid
                    mode="node"
                    groups={hexSummary.groups}
                    labels={labels}
                    hidden={hiddenStates}
                    size={Math.min(20, hexSizeFor(hexSummary.total))}
                    hint={H.nodes.hint}
                    badLabel={H.nodes.badLabel}
                    warnLabel={H.nodes.warnLabel}
                    ariaLabel={H.nodes.aria}
                    onOpen={(item) => navigate(envHref(env, `assets/hosts/${enc(item.id)}`))}
                  />
                </Flex>
              )}
          </Panel>
        </PanelColumn>
      </PanelRow>
    </>
  );
}
