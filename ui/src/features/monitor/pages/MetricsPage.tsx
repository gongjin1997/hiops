// 运行指标（docs/design/页面设计.md 7.16，P8）：关键指标卡 + 两列（接口趋势与路由统计、近 14 天执行趋势与现网版本分布）。
import { lazy, Suspense, useMemo, useState } from "react";
import { Flex, Segmented, Select, Skeleton, Tag, Tooltip } from "antd";
import { msg } from "@/i18n";
import { TimeSeries } from "@/components/Chart/TimeSeries";
import { executionTrend, failedTile, useExecutionOverview } from "@/lib/executions/overview";
import { useMe, useNavigation, usePermissions } from "@/lib/auth";
import { envHref, useRequiredEnvId } from "@/lib/env";
import { formatNumber, formatTime } from "@/lib/format";
import { labelOf } from "@/lib/status";
import {
  useBusinessMetrics,
  useTelemetry,
  type TelemetryRoute,
  type VersionDistributionItem,
} from "../api";
import s from "../monitor.module.css";
import { DataTable, EmptyState, ErrorState, ForbiddenState, Mono, PageLoading, Panel, PanelColumn, PanelRow, RefreshButton, StatTile, Trend, type Column } from "@/foundation";

const ExecutionBars = lazy(() => import("./ExecutionBars"));
const M = msg.monitor;
const K = M.metrics;

function own(map: Record<string, string>, key: string): string | undefined {
  return Object.hasOwn(map, key) ? map[key] : undefined;
}

export function formatMetricRoute(route: string): string {
  const trimmed = route.trim();
  const match = /^(GET|POST|PUT|PATCH|DELETE)\s+(\S+)$/i.exec(trimmed);
  const method = match ? match[1].toUpperCase() : "";
  const rawPath = match ? match[2] : trimmed;
  const cleaned = rawPath
    .replace(/^\/api\/v\d+\//, "")
    .replace(/^environments\/[^/]+\//, "")
    .split("/")
    .filter((seg) => seg && !seg.startsWith("{") && !seg.startsWith(":"));
  let resource: string | undefined;
  for (let len = Math.min(2, cleaned.length); len >= 1; len--) {
    const candidate = cleaned.slice(0, len).join("/");
    resource = own(K.routeResources, candidate);
    if (resource) break;
  }
  if (!resource) {
    for (let i = cleaned.length - 1; i >= 0; i--) {
      resource = own(K.routeResources, cleaned[i]);
      if (resource) break;
    }
  }
  const methodLabel = method ? own(K.routeMethods, method) : undefined;
  const target = resource ?? K.routeFallback;
  return methodLabel ? `${methodLabel} · ${target}` : target;
}

export function MetricsPage() {
  const env = useRequiredEnvId();
  const me = useMe();
  const nav = useNavigation(env);
  const envMatched = !nav.error && nav.data?.environmentId === env;
  if (me.isLoading || (nav.isFetching && !envMatched)) return <PageLoading />;
  if (!envMatched || me.error || !me.data?.user?.id || !nav.data?.permissions?.includes("observe.metric:read")) return <ForbiddenState />;
  const scope = JSON.stringify([env, me.data.user.id, me.data.user.subjectType, nav.data.permissions]);
  return <MetricsContent key={scope} env={env} scope={scope} />;
}

function MetricsContent({ env, scope }: { env: string; scope: string }) {
  const [hours, setHours] = useState<number>(24);
  const [view, setView] = useState<"chart" | "table">("chart");

  const perms = usePermissions(env);
  const canRead = perms.has("ops.record:read");
  const canObserve = perms.has("observe.metric:read");
  const overview = useExecutionOverview(env, canObserve);
  const trend = executionTrend(canObserve && !overview.error ? overview.data?.days : undefined);
  const business = useBusinessMetrics(env, canObserve, scope);
  const telemetry = useTelemetry(env, hours, canObserve, scope);

  const refreshing = overview.isFetching || business.isFetching || telemetry.isFetching;
  const refreshAll = () => {
    void overview.refetch();
    void business.refetch();
    void telemetry.refetch();
  };

  const tm = canObserve && !telemetry.error ? telemetry.data : undefined;
  const apiChart = useMemo(() => {
    const pts = tm?.timeline ?? [];
    return {
      x: pts.map((p) => formatTime(p.hour, overview.zone)),
      series: [
        { name: K.chartCalls, data: pts.map((p) => p.calls), tone: "brand" as const },
        { name: K.chartErrors, data: pts.map((p) => p.errors), tone: "error" as const },
      ],
    };
  }, [tm, overview.zone]);

  const apiChartEmpty = !apiChart.x.length || apiChart.series.every((sr) => sr.data.every((v) => v === null || v === 0));

  const routeCols: Column<TelemetryRoute>[] = [
    {
      key: "route",
      title: K.routeCols.route,
      width: 168,
      render: (_, r) => <Tooltip title={r.route}><span>{formatMetricRoute(r.route)}</span></Tooltip>,
    },
    { key: "calls", title: K.routeCols.calls, width: 72, align: "right", render: (_, r) => formatNumber(r.calls) },
    { key: "cErr", title: K.routeCols.clientErrors, width: 96, align: "right", defaultHidden: true, render: (_, r) => formatNumber(r.clientErrors) },
    { key: "sErr", title: K.routeCols.serverErrors, width: 88, align: "right", render: (_, r) => formatNumber(r.serverErrors) },
    { key: "avg", title: K.routeCols.averageMs, width: 84, align: "right", render: (_, r) => K.ms(Math.round(r.averageMs)) },
    { key: "max", title: K.routeCols.maxMs, width: 88, align: "right", defaultHidden: true, render: (_, r) => K.ms(Math.round(r.maxMs)) },
  ];

  const versionCols: Column<VersionDistributionItem>[] = [
    { key: "service", title: K.versionCols.service, width: 148, render: (_, r) => r.serviceName },
    { key: "product", title: K.versionCols.product, width: 120, defaultHidden: true, render: (_, r) => <span className={s.strong}>{r.product || msg.common.empty}</span> },
    { key: "version", title: K.versionCols.version, width: 112, render: (_, r) => (r.version ? <Mono>{r.version}</Mono> : msg.common.empty) },
    {
      key: "kind",
      title: K.versionCols.kind,
      width: 80,
      render: (_, r) => <Tag variant="outlined">{labelOf(K.targetKinds, r.targetKind, "monitor.targetKind")}</Tag>,
    },
    { key: "instances", title: K.versionCols.instances, width: 76, align: "right", render: (_, r) => formatNumber(r.instanceCount) },
    { key: "replicas", title: K.versionCols.replicas, width: 76, align: "right", defaultHidden: true, render: (_, r) => formatNumber(r.totalReplicas) },
  ];

  const ov = canObserve && !overview.error ? overview.data : undefined;
  const bm = canObserve && !business.error && business.data && (!business.data.envId || business.data.envId === env)
    ? business.data
    : undefined;
  const attentionTotal = (bm?.unconfirmedCount ?? 0) + (bm?.manualInterventionCount ?? 0) + (bm?.failedPrecheckCount ?? 0);
  const queueTotal = (bm?.pendingExecutions ?? 0) + (bm?.runningExecutions ?? 0);
  const openAlerts = bm?.openIncidentsCount ?? 0;

  return (
    <>
      <div className={s.stats}>
        <StatTile
          label={K.statOnline}
          value={ov ? `${formatNumber(ov.online)} / ${formatNumber(ov.nodes)}` : msg.common.empty}
          unit={K.unitNode}
          sub={ov ? K.onlineSub(ov.artifacts, ov.configs) : msg.common.empty}
          to={envHref(env, "assets/hosts")}
        />
        <StatTile
          {...failedTile(env, trend, canRead)}
          sub={trend.delta !== undefined
            ? <Trend bad={trend.delta > 0}>{msg.home.stats.failedCompare(trend.delta)}</Trend>
            : msg.common.empty}
        />
        <StatTile
          label={K.statQueue}
          value={bm ? formatNumber(queueTotal) : msg.common.empty}
          unit={K.unitCount}
          sub={bm ? K.queueSub(bm.pendingExecutions, Math.round(bm.maxPendingWaitSeconds)) : msg.common.empty}
        />
        <StatTile
          label={K.statAttention}
          value={bm ? formatNumber(attentionTotal) : msg.common.empty}
          unit={K.unitCount}
          sub={
            bm ? (
              <Trend bad={attentionTotal > 0}>
                {K.attentionSub(bm.unconfirmedCount, bm.manualInterventionCount, bm.failedPrecheckCount)}
              </Trend>
            ) : (
              msg.common.empty
            )
          }
        />
        <StatTile
          label={K.statAlerts}
          value={bm ? formatNumber(openAlerts) : msg.common.empty}
          unit={K.unitCount}
          sub={bm ? <Trend bad={openAlerts > 0}>{openAlerts > 0 ? M.alerts.states.open : M.alerts.emptyTitle}</Trend> : msg.common.empty}
          to={envHref(env, "monitor/alerts")}
        />
      </div>

      <PanelRow>
        <PanelColumn>
          <Panel
            height="fit"
            title={K.chartApiTitle}
            extra={
              <Flex gap={8} align="center">
                <Select
                  aria-label={K.hoursLabel}
                  className={s.hoursSelect}
                  value={String(hours)}
                  onChange={(v) => setHours(Number(v) || 24)}
                  options={Object.entries(K.hoursOptions).map(([value, label]) => ({ value, label }))}
                />
                <RefreshButton onRefresh={refreshAll} refreshing={refreshing} />
              </Flex>
            }
          >
            <div className={view === "table" ? s.tableBody : undefined}>
              {telemetry.isLoading ? (
                <Skeleton active title={false} paragraph={{ rows: 2 }} />
              ) : telemetry.error ? (
                <ErrorState compact error={telemetry.error} onRetry={() => void telemetry.refetch()} />
              ) : apiChartEmpty ? (
                <EmptyState compact title={msg.common.chartEmpty} />
              ) : (
                <TimeSeries
                  x={apiChart.x}
                  series={apiChart.series}
                  unit={K.unitCall}
                  ariaLabel={K.chartApiTitle}
                  asTable={view === "table"}
                  height={144}
                />
              )}
            </div>
          </Panel>
          <DataTable<TelemetryRoute>
            id="monitor.metrics.routes"
            panel={{ title: K.routesTitle, subtitle: K.hoursOptions[String(hours)] }}
            noFoot
            rowKey={(r) => r.route}
            columns={routeCols}
            data={tm ? tm.routes : undefined}
            query={telemetry}
            empty={{ title: K.emptyRoutes }}
          />
        </PanelColumn>

        <PanelColumn>
          <Panel
            height="fit"
            title={K.chartReleaseTitle}
            extra={
              <Segmented
                size="small"
                value={view}
                onChange={(v) => setView(v as "chart" | "table")}
                options={[
                  { value: "chart", label: M.common.asChart },
                  { value: "table", label: M.common.asTable },
                ]}
              />
            }
          >
            <div className={view === "table" ? s.tableBody : undefined}>
              {overview.isLoading ? <Skeleton active title={false} paragraph={{ rows: 2 }} /> :
                overview.error ? <ErrorState compact error={overview.error} onRetry={() => void overview.refetch()} /> :
                !trend.days.length ? <EmptyState compact title={msg.common.chartEmpty} /> :
                !trend.total ? <EmptyState compact title={msg.home.trend.emptyTitle} /> :
                view === "table" ? (
                  <TimeSeries
                    x={trend.days.map((d) => d.day)}
                    series={[
                      { name: K.chartTotal, data: trend.days.map((d) => d.total) },
                      { name: K.chartDone, data: trend.days.map((d) => d.done ?? null) },
                      { name: K.chartFailed, data: trend.days.map((d) => d.failed ?? null) },
                    ]}
                    ariaLabel={K.chartReleaseTitle}
                    asTable
                  />
                ) : (
                  <Suspense fallback={<Skeleton active />}>
                    <ExecutionBars env={env} days={trend.days} canRead={canRead} />
                  </Suspense>
                )}
            </div>
          </Panel>
          <DataTable<VersionDistributionItem>
            id="monitor.metrics.versions"
            panel={{ title: K.versionsTitle }}
            noFoot
            rowKey={(r) => `${r.envId ?? env}:${r.product}:${r.serviceName}:${r.version}:${r.targetKind}`}
            columns={versionCols}
            data={bm ? (bm.versionDistribution ?? []) : undefined}
            query={business}
            empty={{ title: K.emptyVersions }}
          />
        </PanelColumn>
      </PanelRow>
    </>
  );
}
