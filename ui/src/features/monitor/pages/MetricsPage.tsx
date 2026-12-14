// 运行指标（DESIGN.md 7.16，P8）：关键指标卡 + 接口调用量与近 14 天趋势图（可切数据表）+ 路由统计与现网版本分布。
import { lazy, Suspense, useMemo, useState } from "react";
import { Segmented, Skeleton } from "antd";
import { msg } from "@/i18n";
import { Card, CardBody, CardHead, CardScroll, Col, Row, Stack } from "@/components/Card/Card";
import { TimeSeries } from "@/components/Chart/TimeSeries";
import { DataTable, type Column } from "@/components/DataTable/DataTable";
import { Mono } from "@/components/Display/Display";
import { StatTile, Trend } from "@/components/Info/Info";
import { Tag } from "@/components/Status/Status";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { EmptyState, ErrorState } from "@/components/States/States";
import { activateSpace, executionTrend, failedTile, useExecutionOverview } from "@/lib/executions/overview";
import { usePermissions } from "@/lib/auth";
import { envHref, useRequiredEnvId } from "@/lib/env";
import { formatNumber, formatTime } from "@/lib/format";
import {
  useBusinessMetrics,
  useTelemetry,
  type TelemetryRoute,
  type VersionDistributionItem,
} from "../api";
import s from "../monitor.module.css";

const ExecutionBars = lazy(() => import("./ExecutionBars"));
const M = msg.monitor;
const K = M.metrics;

export function MetricsPage() {
  const env = useRequiredEnvId();
  const [hours, setHours] = useState<number>(24);
  const [view, setView] = useState<"chart" | "table">("chart");

  const perms = usePermissions(env);
  const canRead = perms.has("ops.record:read");
  const canObserve = perms.has("observe.metric:read");
  const overview = useExecutionOverview(env, canObserve);
  const trend = executionTrend(canObserve && !overview.error ? overview.data?.days : undefined);
  const business = useBusinessMetrics(env);
  const telemetry = useTelemetry(env, hours);

  const refreshing = overview.isFetching || business.isFetching || telemetry.isFetching;
  const refreshAll = () => {
    void overview.refetch();
    void business.refetch();
    void telemetry.refetch();
  };

  const apiChart = useMemo(() => {
    const pts = telemetry.data?.timeline ?? [];
    return {
      x: pts.map((p) => formatTime(p.hour, overview.zone)),
      series: [
        { name: K.chartCalls, data: pts.map((p) => p.calls), tone: "brand" as const },
        { name: K.chartErrors, data: pts.map((p) => p.errors), tone: "error" as const },
      ],
    };
  }, [telemetry.data, overview.zone]);

  const routeCols: Column<TelemetryRoute>[] = [
    { key: "route", title: K.routeCols.route, render: (_, r) => <Mono>{r.route}</Mono> },
    { key: "calls", title: K.routeCols.calls, width: 112, align: "right", render: (_, r) => formatNumber(r.calls) },
    { key: "cErr", title: K.routeCols.clientErrors, width: 112, align: "right", render: (_, r) => formatNumber(r.clientErrors) },
    { key: "sErr", title: K.routeCols.serverErrors, width: 112, align: "right", render: (_, r) => formatNumber(r.serverErrors) },
    { key: "avg", title: K.routeCols.averageMs, width: 112, align: "right", render: (_, r) => K.ms(Math.round(r.averageMs)) },
    { key: "max", title: K.routeCols.maxMs, width: 112, align: "right", render: (_, r) => K.ms(Math.round(r.maxMs)) },
  ];

  const versionCols: Column<VersionDistributionItem>[] = [
    { key: "product", title: K.versionCols.product, width: 160, render: (_, r) => <span className={s.strong}>{r.product}</span> },
    { key: "service", title: K.versionCols.service, render: (_, r) => r.serviceName },
    { key: "version", title: K.versionCols.version, width: 160, render: (_, r) => <Mono>{r.version}</Mono> },
    {
      key: "kind",
      title: K.versionCols.kind,
      width: 108,
      render: (_, r) => <Tag outline>{K.targetKinds[r.targetKind] ?? r.targetKind}</Tag>,
    },
    { key: "instances", title: K.versionCols.instances, width: 96, align: "right", render: (_, r) => formatNumber(r.instanceCount) },
    { key: "replicas", title: K.versionCols.replicas, width: 96, align: "right", render: (_, r) => formatNumber(r.totalReplicas) },
  ];

  const ov = overview.data;
  const bm = business.data;
  const attentionTotal = (bm?.unconfirmedCount ?? 0) + (bm?.manualInterventionCount ?? 0) + (bm?.failedPrecheckCount ?? 0);
  const queueTotal = (bm?.pendingExecutions ?? 0) + (bm?.runningExecutions ?? 0);
  const openAlerts = bm?.openIncidentsCount ?? 0;

  return (
    <Stack>
      <Toolbar
        filters={[
          {
            key: "hours",
            label: K.hoursLabel,
            value: String(hours),
            width: 188,
            onChange: (v) => setHours(Number(v ?? 24) || 24),
            options: Object.entries(K.hoursOptions).map(([value, label]) => ({ value, label })),
          },
        ]}
        updatedAt={Math.max(overview.dataUpdatedAt, business.dataUpdatedAt, telemetry.dataUpdatedAt) || undefined}
        onRefresh={refreshAll}
        refreshing={refreshing}
        tools={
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
      />

      <div className={s.stats}>
        <StatTile
          label={K.statOnline}
          value={ov ? `${formatNumber(ov.online)} / ${formatNumber(ov.nodes)}` : msg.common.empty}
          unit={K.unitNode}
          sub={ov ? K.onlineSub(ov.artifacts, ov.configs) : msg.common.empty}
          to={envHref(env, "assets/hosts")}
        />
        <div className={s.failure} onKeyDown={activateSpace}>
          <StatTile
            {...failedTile(env, trend, canRead)}
            sub={trend.delta !== undefined
              ? <Trend bad={trend.delta > 0}>{msg.home.stats.failedCompare(trend.delta)}</Trend>
              : msg.common.empty}
          />
        </div>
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

      <CardScroll className={s.reports}>
        <Row>
          <Col>
            <Card>
              <CardHead title={K.chartApiTitle} sub={K.hoursOptions[String(hours)]} />
              <CardBody className={view === "table" ? s.tableBody : undefined}>
                <TimeSeries
                  x={apiChart.x}
                  series={apiChart.series}
                  unit={K.unitCall}
                  ariaLabel={K.chartApiTitle}
                  asTable={view === "table"}
                />
              </CardBody>
            </Card>
          </Col>
          <Col>
            <Card>
              <CardHead title={K.chartReleaseTitle} />
              <CardBody className={view === "table" ? s.tableBody : undefined}>
                {overview.isLoading ? <Skeleton active title={false} paragraph={{ rows: 2 }} /> :
                  overview.error ? <ErrorState error={overview.error} onRetry={() => void overview.refetch()} /> :
                  !trend.days.length ? <EmptyState title={msg.common.chartEmpty} /> :
                  !trend.total ? <EmptyState title={msg.home.trend.emptyTitle} /> :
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
              </CardBody>
            </Card>
          </Col>
        </Row>

        <Card>
          <CardHead title={K.routesTitle} sub={K.hoursOptions[String(hours)]} line />
          <DataTable<TelemetryRoute>
            inset
            noFoot
            rowKey={(r) => r.route}
            columns={routeCols}
            data={telemetry.data?.routes ?? []}
            query={telemetry}
            empty={{ title: K.emptyRoutes }}
          />
        </Card>

        <Card>
          <CardHead title={K.versionsTitle} line />
          <DataTable<VersionDistributionItem>
            inset
            noFoot
            rowKey={(r) => `${r.product}:${r.serviceName}:${r.version}:${r.targetKind}`}
            columns={versionCols}
            data={bm?.versionDistribution ?? []}
            query={business}
            empty={{ title: K.emptyVersions }}
          />
        </Card>
      </CardScroll>
    </Stack>
  );
}
