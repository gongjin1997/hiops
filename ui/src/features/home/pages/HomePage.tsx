// 运维总览（DESIGN.md 7.2，P8）：四张统计卡 + 左宽右窄两列（待我处理、最近工程与部署 / 近 14 天趋势、节点健康蜂窝图）。
import { useState } from "react";
import { Link, useNavigate } from "react-router";
import { Button, Skeleton } from "antd";
import { ClipboardCheck } from "lucide-react";
import { msg } from "@/i18n";
import { Card, CardBody, CardHead, CardScroll, Stack } from "@/components/Card/Card";
import { MiniBars } from "@/components/Chart/MiniCharts";
import { DataTable, NameLink, type Column, TIME_WIDTH } from "@/components/DataTable/DataTable";
import { Time } from "@/components/Display/Display";
import { HexGrid, HexLegend, hexSizeFor } from "@/components/Hex/HexGrid";
import { StatRow, StatTile, Trend } from "@/components/Info/Info";
import { StageBar } from "@/components/Progress/Progress";
import { EmptyState, ErrorState, ForbiddenState } from "@/components/States/States";
import { StatusDot } from "@/components/Status/Status";
import { RecentCard } from "../RecentCard";
import { AttentionCard, AttentionTile, useAttention } from "../AttentionCard";
import { useMe, usePermissions, useNavigation } from "@/lib/auth";
import { envHref, useRequiredEnvId } from "@/lib/env";
import { formatNumber } from "@/lib/format";
import { enc } from "@/lib/request/client";
import { RefreshButton } from "@/components/Toolbar/Toolbar";
import { HStack, Sub } from "@/components/Layout/Layout";
import type { Tone } from "@/lib/status";
import { inProgress, useProjectIndex } from "@/lib/overview/projects";
import { summarize, useHealth, labels, PendingHealth } from "@/lib/overview/health";
import { useHomeHosts, type HomeProject } from "../api";
import L from "@/lib/overview/summary.json";
import { activateSpace, dayLink, executionTrend, failedTile, useExecutionOverview } from "@/lib/executions/overview";
import s from "../home.module.css";

const H = msg.home;

const projectTone = (st: string): Tone => {
  switch (st) {
    case "accepted":
      return "success";
    case "verify_failed":
    case "failed":
      return "error";
    case "stopped":
    case "pending_acceptance":
      return "warning";
    case "running":
    case "verifying":
      return "processing";
    default:
      return "neutral";
  }
};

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
  if (me.isLoading || nav.isFetching) return <Skeleton active />;
  if (nav.error || me.error || !me.data?.user?.id || nav.data?.environmentId !== env) return <ForbiddenState />;
  const actor = me.data.user.id;
  const scope = JSON.stringify([env, actor, me.data.user.subjectType, nav.data.permissions]);
  return <Summary key={scope} env={env} actor={actor} scope={scope} />;
}

function Summary({ env, actor, scope }: { env: string; actor: string; scope: string }) {
  const navigate = useNavigate();
  const perms = usePermissions(env);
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
      render: (_, r) => <NameLink to={envHref(env, `delivery/projects/${enc(r.id)}`)}>{r.name}</NameLink>,
    },
    { key: "scenario", title: H.projects.cols.scenario, width: 108, render: (_, r) => r.scenarioLabel || r.scenario },
    {
      key: "stage",
      title: H.projects.cols.stage,
      width: 176,
      render: (_, r) => {
        const st = projectStageDone(r);
        return (
          <StageBar
            total={Math.max(1, r.stageCount || 4)}
            done={st.done}
            failed={st.failed}
            allOk={st.allOk}
            label={msg.delivery.status[r.status] ?? r.currentStep}
          />
        );
      },
    },
    {
      key: "status", priority: 1,
      title: H.projects.cols.status,
      width: 104,
      render: (_, r) => <StatusDot tone={projectTone(r.status)}>{msg.delivery.status[r.status] ?? r.status}</StatusDot>,
    },
    { key: "updated", title: H.projects.cols.updatedAt, width: TIME_WIDTH, keepWidth: true, render: (_, r) => <Time value={r.updatedAt} /> },
  ];

  const toggleHexState = (st: string) =>
    setHiddenStates((prev) => (prev.includes(st) ? prev.filter((x) => x !== st) : [...prev, st]));

  return (
    <Stack>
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
        <div className={s.failure} onKeyDown={activateSpace}>
          <StatTile
            {...failedTile(env, trend, canExecRead)}
            sub={trend.delta !== undefined
              ? <Trend bad={trend.delta > 0}>{msg.home.stats.failedCompare(trend.delta)}</Trend>
              : msg.common.empty}
          />
        </div>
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

      <div className={s.grid}>
        <div className={s.col}>
          <AttentionCard key={attention.scope} model={attention} />

          <RecentCard env={env} actor={actor} canDelivery={canDelivery}
            refresh={<RefreshButton onRefresh={() => void projects.refetch()} refreshing={projects.isFetching} />}>
            {!canDelivery ? <ForbiddenState /> : (
            <DataTable<HomeProject>
              inset
              noFoot
              rowKey={(r) => r.id}
              columns={projectCols}
              data={rows?.slice(0, 8)}
              query={projects}
              empty={{
                title: H.projects.emptyTitle,
                description: H.projects.emptyDesc,
                action: canDeliveryWrite ? (
                  <Button size="small" type="primary" icon={<ClipboardCheck size={14} aria-hidden />} onClick={() => navigate(envHref(env, "delivery/projects/new"))}>
                    {H.projects.create}
                  </Button>
                ) : undefined,
              }}
            />
            )}
          </RecentCard>
        </div>

        <div className={s.col}>
          <Card>
            <CardHead
              title={H.trend.title}
              extra={
                trend.days.length > 0 && trend.done !== undefined && (
                  <span className={s.link}>{H.trend.summary(trend.total, trend.done)}</span>
                )
              }
            />
            <CardBody>
              {!canObserve ? <ForbiddenState /> :
                overview.isLoading ? <Skeleton active title={false} paragraph={{ rows: 2 }} /> :
                overview.error ? <ErrorState error={overview.error} onRetry={() => void overview.refetch()} /> :
                !trend.days.length ? <EmptyState title={msg.common.chartEmpty} /> :
                !trend.total ? <EmptyState title={msg.home.trend.emptyTitle} /> : (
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
            </CardBody>
          </Card>

          <Card fill>
            <CardHead
              title={H.nodes.title}
              sub={ready && hexSummary.total > 0 ? H.nodes.sub(hexSummary.total) : undefined}
              extra={
                canHosts && (
                  <HStack>
                    <RefreshButton onRefresh={refresh} refreshing={hosts.isFetching || health.loading} />
                    <Link to={envHref(env, "assets/hosts?view=hex")} className={s.link}>{H.nodes.viewAll}</Link>
                  </HStack>
                )
              }
              line
            />
            <CardScroll>
              <CardBody className={s.hexWrap}>
                {!canHosts ? <ForbiddenState /> :
                  hosts.error ? <ErrorState error={hosts.error} onRetry={refresh} /> :
                  !ready ? <Skeleton active /> :
                  hexSummary.total === 0 ? (
                  <EmptyState
                    title={H.nodes.emptyTitle}
                    description={H.nodes.emptyDesc}
                    action={
                      canHostsWrite ? (
                        <Button size="small" type="primary" onClick={() => navigate(envHref(env, "assets/hosts"))}>
                          {H.nodes.addHost}
                        </Button>
                      ) : undefined
                    }
                  />
                ) : (
                  <>
                    <HexLegend
                      mode="node"
                      counts={hexSummary.counts}
                      hidden={hiddenStates}
                      onToggle={toggleHexState}
                      labels={labels}
                    />
                    <PendingHealth count={counts.unknown} hidden={hiddenStates.includes("unknown")} toggle={() => toggleHexState("unknown")} />
                    {health.hint && <Sub>{health.hint}</Sub>}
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
                  </>
                )}
              </CardBody>
            </CardScroll>
          </Card>
        </div>
      </div>
    </Stack>
  );
}
