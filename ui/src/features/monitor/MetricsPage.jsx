// 运行指标（P6-13，DESIGN.md 7.16 + P5-12 业务维度：队列等待、待核对、需人工处理、预检失败、现网版本分布、接口延迟）。
import React from "react";
import { CardHead, DataTable, ErrorState, LoadingSkeleton, StatTile, Toolbar } from "../../components";
import { api, envPath } from "../../lib/request/client";
import { useAuth } from "../../lib/auth";
import { useQuery } from "../../lib/query";
import { formatDuration, normalizeList } from "../../lib/format";

export default function MetricsPage() {
  const { activeEnvId } = useAuth();
  const bizQ = useQuery(["metrics-business", activeEnvId], () => api.get(envPath(activeEnvId, "/metrics/business")), { enabled: Boolean(activeEnvId), pollMs: 15000 });
  const telQ = useQuery(["metrics-telemetry", activeEnvId], () => api.get(envPath(activeEnvId, "/telemetry")).catch(() => ({})), { enabled: Boolean(activeEnvId) });

  if (bizQ.loading && !bizQ.data) return <section className="card fill"><LoadingSkeleton rows={6} /></section>;
  if (bizQ.error && !bizQ.data) return <section className="card fill"><ErrorState error={bizQ.error} onRetry={bizQ.refetch} /></section>;

  const m = bizQ.data || {};
  const dist = Array.isArray(m.versionDistribution) ? m.versionDistribution : [];
  const telSeries = normalizeList(telQ.data?.items || telQ.data?.series || telQ.data);

  return (
    <div className="col fill">
      <div className="stats">
        <StatTile label="待推进执行" value={m.pendingExecutions || 0} unit="个" sub={`平均等待 ${formatDuration(m.avgPendingWaitSeconds || 0)} · 最长 ${formatDuration(m.maxPendingWaitSeconds || 0)}`} />
        <StatTile label="待核对" value={m.unconfirmedCount || 0} unit="个" tone={(m.unconfirmedCount || 0) > 0 ? "warning" : undefined} sub="节点超时未确认终态" />
        <StatTile label="需人工处理" value={m.manualInterventionCount || 0} unit="个" tone={(m.manualInterventionCount || 0) > 0 ? "error" : undefined} sub="隔离的异常坏数据对象" />
        <StatTile label="最近预检未通过" value={m.failedPrecheckCount || 0} unit="项" tone={(m.failedPrecheckCount || 0) > 0 ? "error" : undefined} sub={`活跃告警 ${m.openIncidentsCount || 0} 条`} />
      </div>

      <section className="card fill">
        <CardHead title="现网服务版本分布与运行遥测" />
        <Toolbar updatedAt={bizQ.updatedAt} onRefresh={() => { bizQ.refetch(); telQ.refetch(); }} />
        <div className="split fill">
          <div className="pane fill">
            <DataTable
              compact
              inset
              rows={dist}
              emptyTitle="暂无现网版本分布数据"
              columns={[
                { key: "product", title: "产品" },
                { key: "serviceName", title: "服务", render: (r) => <span className="name">{r.serviceName}</span> },
                { key: "version", title: "版本", mono: true },
                { key: "targetKind", title: "形态" },
                { key: "totalReplicas", title: "实例 / 副本", num: true, render: (r) => r.totalReplicas || r.instanceCount || 1 },
              ]}
            />
          </div>
          <div className="pane fill">
            <DataTable
              compact
              inset
              rows={telSeries}
              emptyTitle="暂无接口延迟遥测数据"
              columns={[
                { key: "bucket", title: "时间片", mono: true, render: (r) => r.bucket || r.minute || r.path || "—" },
                { key: "requests", title: "请求数", num: true, render: (r) => r.requests ?? r.count ?? 0 },
                { key: "errors", title: "错误数", num: true, render: (r) => r.errors ?? 0 },
                { key: "avgLatencyMs", title: "平均耗时（ms）", num: true, render: (r) => r.avgLatencyMs ?? r.p95Ms ?? 0 },
              ]}
            />
          </div>
        </div>
      </section>
    </div>
  );
}
