// 运维总览（P6-05，DESIGN.md 7.2 / 01-workbench.png + 2026-12-11 业务评审维度：待核对、需人工处理、预检未通过、现网版本分布）。
import React from "react";
import {
  CardHead,
  DataTable,
  EmptyState,
  ErrorState,
  Icon,
  LoadingSkeleton,
  StatTile,
  StatusDot,
  Tag,
} from "../../components";
import { api, envPath } from "../../lib/request/client";
import { useAuth } from "../../lib/auth";
import { useQuery } from "../../lib/query";
import { Link } from "../../lib/router";
import { formatDuration, formatRelativeTime, normalizeList } from "../../lib/format";
import { SCENARIO_META } from "../../lib/status";

export default function OverviewPage() {
  const { activeEnvId, hasPermission } = useAuth();
  const base = `/console/env/${encodeURIComponent(activeEnvId || "main")}`;

  const overviewQ = useQuery(
    ["overview", activeEnvId],
    () => api.get(envPath(activeEnvId, "/overview"), { query: { days: 14 } }),
    { enabled: Boolean(activeEnvId), pollMs: 15000 },
  );
  const approvalsQ = useQuery(
    ["overview-approvals", activeEnvId],
    () => api.get(envPath(activeEnvId, "/approvals"), { query: { scope: "mine" } }),
    { enabled: Boolean(activeEnvId) },
  );
  const nodesQ = useQuery(
    ["overview-nodes", activeEnvId],
    () => api.get(envPath(activeEnvId, "/nodes")),
    { enabled: Boolean(activeEnvId) },
  );

  if (overviewQ.loading && !overviewQ.data) {
    return <section className="card fill"><LoadingSkeleton rows={8} /></section>;
  }
  if (overviewQ.error && !overviewQ.data) {
    return <section className="card fill"><ErrorState error={overviewQ.error} onRetry={overviewQ.refetch} /></section>;
  }

  const ov = overviewQ.data || {};
  const biz = ov.business || {};
  const days = Array.isArray(ov.days) ? ov.days : [];
  const maxDayTotal = Math.max(1, ...days.map((d) => Number(d.total || 0)));
  const sum14 = days.reduce((a, d) => a + Number(d.total || 0), 0);
  const ok14 = days.reduce((a, d) => a + Number(d.done || 0), 0);

  const pendingApprovals = normalizeList(approvalsQ.data).filter((a) => a.status === "pending" || a.status === "awaiting_approval" || a.canDecide);
  const nodes = normalizeList(nodesQ.data);
  const recentDeliveries = Array.isArray(ov.recentDeliveries) ? ov.recentDeliveries : [];
  const versionDist = Array.isArray(biz.versionDistribution) ? biz.versionDistribution : [];

  const quickEntries = [
    { label: "新建交付工程", icon: "box", to: `${base}/delivery/projects/new`, perm: "delivery.project:write" },
    { label: "发布记录", icon: "rocket", to: `${base}/release/releases`, perm: "release.release:read" },
    { label: "文件分发", icon: "upload", to: `${base}/ops/dispatch`, perm: "ops.dispatch:execute" },
    { label: "命令执行", icon: "terminal", to: `${base}/ops/command`, perm: "ops.command:execute" },
    { label: "部署堆栈", icon: "layers", to: `${base}/apps/stacks`, perm: "deploy.stack:read" },
    { label: "主机资产", icon: "server", to: `${base}/assets/hosts`, perm: "cmdb.asset:read" },
  ].filter((e) => hasPermission(e.perm));

  const attentionCount = Number(biz.unconfirmedCount || 0) + Number(biz.manualInterventionCount || 0) + Number(biz.failedPrecheckCount || 0);

  return (
    <div className="col fill">
      {/* 顶部 4 张关键指标卡（含业务评审要求的队列等待、待核对、需人工处理、预检未通过） */}
      <div className="stats">
        <StatTile
          label="待我审批"
          value={pendingApprovals.length}
          unit="项"
          tone={pendingApprovals.length > 0 ? "warning" : undefined}
          sub={`活跃告警 ${biz.openIncidentsCount || 0} 条`}
          to={`${base}/approvals`}
        />
        <StatTile
          label="执行内核队列"
          value={Number(biz.pendingExecutions || 0) + Number(biz.runningExecutions || 0)}
          unit="个"
          sub={`待推进 ${biz.pendingExecutions || 0} · 最长等待 ${formatDuration(biz.maxPendingWaitSeconds || 0)}`}
          to={`${base}/ops/records`}
        />
        <StatTile
          label="待核对 / 需人工处理 / 预检失败"
          value={attentionCount}
          unit="项"
          tone={attentionCount > 0 ? "error" : undefined}
          sub={`待核对 ${biz.unconfirmedCount || 0} · 需人工 ${biz.manualInterventionCount || 0} · 预检失败 ${biz.failedPrecheckCount || 0}`}
          to={`${base}/monitor/metrics`}
        />
        <StatTile
          label="在线执行节点"
          value={ov.online || 0}
          unit={`/ ${ov.nodes || 0}`}
          tone={(ov.nodes || 0) > 0 && (ov.online || 0) < (ov.nodes || 0) ? "warning" : undefined}
          sub={`制品 ${ov.artifacts || 0} · 配置文件 ${ov.configs || 0}`}
          to={`${base}/assets/nodes`}
        />
      </div>

      {/* 两列等高填满视口，滚动发生在卡片内部 */}
      <div className="row fill">
        <div className="col fill" style={{ flex: 7 }}>
          <section className="card stack">
            <CardHead
              title="待我处理"
              extra={<Link to={`${base}/approvals`} className="btn link">查看全部</Link>}
            />
            {pendingApprovals.length === 0 ? (
              <div style={{ padding: "16px 24px" }} className="hint">当前没有待你审批或处理的事项。</div>
            ) : (
              <DataTable
                compact
                rows={pendingApprovals.slice(0, 5)}
                columns={[
                  { key: "type", title: "类型", render: (r) => <Tag>{r.type || "审批"}</Tag> },
                  { key: "title", title: "事项", render: (r) => <span className="name">{r.title || r.summary || r.id}</span> },
                  { key: "createdAt", title: "时间", render: (r) => formatRelativeTime(r.createdAt) },
                  { key: "go", title: "操作", align: "right", render: () => <Link to={`${base}/approvals`} className="btn link">去处理</Link> },
                ]}
              />
            )}
          </section>

          <section className="card fill">
            <CardHead
              title="最近交付与现网版本分布"
              extra={<Link to={`${base}/delivery/projects`} className="btn link">交付工程</Link>}
            />
            <div className="split fill">
              <div className="pane fill">
                <DataTable
                  compact
                  inset
                  rows={recentDeliveries}
                  emptyTitle="暂无交付工程"
                  emptyDesc="前往交付管理创建一个第 2 轨交付工程"
                  columns={[
                    {
                      key: "name",
                      title: "交付工程",
                      render: (r) => (
                        <Link to={`${base}/delivery/projects/${encodeURIComponent(r.id)}`} className="name">
                          {r.name}
                        </Link>
                      ),
                    },
                    { key: "scenario", title: "场景", render: (r) => <Tag>{SCENARIO_META[r.scenario]?.label || r.scenario}</Tag> },
                    { key: "targetVersion", title: "目标版本", mono: true },
                    { key: "status", title: "状态", render: (r) => <StatusDot status={r.status} /> },
                  ]}
                />
              </div>
              <div className="pane fill">
                <DataTable
                  compact
                  inset
                  rows={versionDist}
                  emptyTitle="暂无现网版本台账"
                  emptyDesc="完成一次交付部署后自动写入现网台账"
                  columns={[
                    { key: "serviceName", title: "服务", render: (r) => <span className="name">{r.serviceName}</span> },
                    { key: "version", title: "现网版本", mono: true },
                    { key: "totalReplicas", title: "实例 / 副本", num: true, render: (r) => r.totalReplicas || r.instanceCount || 1 },
                  ]}
                />
              </div>
            </div>
          </section>
        </div>

        <div className="col fill" style={{ flex: 5 }}>
          <section className="card stack">
            <CardHead
              title="节点健康"
              extra={<Link to={`${base}/assets/nodes`} className="btn link">执行节点</Link>}
            />
            <div className="card-pad">
              {nodes.length === 0 ? (
                <EmptyState icon="server" title="还没有执行节点" desc="前往主机资产接入 Go Agent 或登记 Salt 主控" />
              ) : (
                <>
                  <div className="health-grid">
                    {nodes.slice(0, 60).map((n) => {
                      const online = n.online || n.status === "online";
                      const st = n.disabledAt ? "" : online ? "online" : "offline";
                      return (
                        <Link
                          key={n.id || n.name}
                          to={`${base}/assets/nodes`}
                          className={`health-dot ${st}`}
                          title={`${n.name || n.id}（${online ? "在线" : "离线"}）`}
                          aria-label={`${n.name || n.id} ${online ? "在线" : "离线"}`}
                        />
                      );
                    })}
                  </div>
                  <div className="legend">
                    <StatusDot tone="success" label={`在线 ${ov.online || 0}`} />
                    <StatusDot tone="error" label={`离线 ${Math.max(0, (ov.nodes || 0) - (ov.online || 0))}`} />
                  </div>
                </>
              )}
            </div>
          </section>

          <section className="card stack">
            <CardHead
              title="近 14 天发布次数"
              extra={<span className="hint num">共 {sum14} 次，成功 {ok14} 次</span>}
            />
            <div className="card-pad">
              <div className="mini-bars" role="img" aria-label={`近 14 天共发布 ${sum14} 次，成功 ${ok14} 次`}>
                {days.map((d, idx) => {
                  const pct = Math.max(8, Math.round((Number(d.total || 0) / maxDayTotal) * 100));
                  return (
                    <span
                      key={d.day || idx}
                      className={`b ${idx === days.length - 1 ? "today" : ""}`}
                      style={{ height: `${pct}%` }}
                      title={`${d.day}：共 ${d.total} 次，成功 ${d.done} 次`}
                    />
                  );
                })}
              </div>
            </div>
          </section>

          <section className="card fill">
            <CardHead title="常用入口" />
            <div className="card-pad scroll fill">
              <div className="quick-grid">
                {quickEntries.map((item) => (
                  <Link key={item.to} to={item.to} className="quick-link">
                    <Icon name={item.icon} size={18} />
                    <span>{item.label}</span>
                  </Link>
                ))}
              </div>
            </div>
          </section>
        </div>
      </div>
    </div>
  );
}
