// 运维总览（DESIGN.md 7.2，P8）：现场准备卡 + 四张统计卡 + 左宽右窄两列（待我处理、最近工程 / 近 14 天趋势、节点健康蜂窝图）。
import { useMemo, useState } from "react";
import { Link, useNavigate } from "react-router";
import { Button } from "antd";
import { AlertTriangle, CheckCircle2, ClipboardCheck, ShieldAlert } from "lucide-react";
import { msg } from "@/i18n";
import { Card, CardBody, CardHead, CardScroll, Stack } from "@/components/Card/Card";
import { MiniBars } from "@/components/Chart/MiniCharts";
import { DataTable, NameLink, type Column } from "@/components/DataTable/DataTable";
import { Time } from "@/components/Display/Display";
import { HexGrid, HexLegend, hexSizeFor, type HexGroup, type HexItem } from "@/components/Hex/HexGrid";
import { ListRow, StatRow, StatTile, Trend } from "@/components/Info/Info";
import { StageBar } from "@/components/Progress/Progress";
import { EmptyState } from "@/components/States/States";
import { StatusDot, StatusTag } from "@/components/Status/Status";
import { useMe, usePermissions } from "@/lib/auth";
import { envHref, useRequiredEnvId } from "@/lib/env";
import { formatNumber } from "@/lib/format";
import { enc } from "@/lib/request/client";
import type { Tone } from "@/lib/status";
import {
  useHomeAttentionExecutions,
  useHomeBusiness,
  useHomeHosts,
  useHomeIncidents,
  useHomeOverview,
  useHomeProjects,
  usePlatformIntegrationSignals,
  useProductVersionsCount,
  type HomeProject,
} from "../api";
import s from "../home.module.css";

const H = msg.home;

const projectTone = (st: string): Tone => {
  switch (st) {
    case "accepted":
      return "success";
    case "failed":
      return "error";
    case "awaiting_acceptance":
      return "warning";
    case "running":
    case "verifying":
    case "prechecking":
    case "planning":
      return "processing";
    default:
      return "neutral";
  }
};

function projectStageDone(p: HomeProject): { done: number; failed: boolean; allOk: boolean } {
  const total = Math.max(1, p.stageCount || 4);
  if (p.status === "accepted") return { done: total, failed: false, allOk: true };
  if (p.status === "awaiting_acceptance") return { done: Math.max(1, total - 1), failed: false, allOk: false };
  if (p.status === "verifying") return { done: Math.max(1, total - 2), failed: false, allOk: false };
  if (p.status === "running") return { done: Math.max(1, Math.floor(total / 2)), failed: false, allOk: false };
  if (p.status === "failed") return { done: 1, failed: true, allOk: false };
  return { done: 0, failed: false, allOk: false };
}

export function HomePage() {
  const env = useRequiredEnvId();
  const navigate = useNavigate();
  const me = useMe();
  const perms = usePermissions(env);
  const [hideReadiness, setHideReadiness] = useState(false);
  const [hiddenStates, setHiddenStates] = useState<string[]>([]);

  const isAdmin = !!me.data?.user.isAdmin;
  const canObserve = perms.has("observe.metric:read");
  const canDelivery = perms.has("delivery.project:read");
  const canDeliveryWrite = perms.has("delivery.project:write");
  const canHosts = perms.has("cmdb.asset:read");
  const canHostsWrite = perms.has("cmdb.asset:write");
  const canExecRead = perms.has("ops.record:read");
  const canWriteAnything = canDeliveryWrite || canHostsWrite || perms.has("observe.alert:handle");

  const overview = useHomeOverview(env, canObserve);
  const business = useHomeBusiness(env, canObserve);
  const projects = useHomeProjects(env, canDelivery);
  const incidents = useHomeIncidents(env, canObserve);
  const executions = useHomeAttentionExecutions(env, canExecRead);
  const hosts = useHomeHosts(env, canHosts);
  const integSignals = usePlatformIntegrationSignals(isAdmin && perms.has("system.integration:read"));
  const versionCount = useProductVersionsCount(isAdmin && perms.has("delivery.version:read"));

  // 现场准备进度（仅平台管理员可见；全部就绪后自动收起）
  const readinessItems = useMemo(() => {
    if (!isAdmin) return [];
    const integ = integSignals.data?.integrations;
    const storageReady = !!(integ?.storage?.configured && integ?.storage?.enabled);
    const registryReady = !!(integ?.registry?.configured && integ?.registry?.enabled);
    const hostsReady = (hosts.data?.length ?? 0) > 0;
    const versionsReady = (versionCount.data ?? 0) > 0;
    return [
      { key: "storage", label: H.readiness.storage, ready: storageReady, to: "/console/admin/integrations/storage", cta: H.readiness.goConfig },
      { key: "registry", label: H.readiness.registry, ready: registryReady, to: "/console/admin/integrations/registry", cta: H.readiness.goConfig },
      { key: "hosts", label: H.readiness.hosts, ready: hostsReady, to: envHref(env, "assets/hosts"), cta: H.readiness.goHosts },
      { key: "versions", label: H.readiness.versions, ready: versionsReady, to: envHref(env, "delivery/versions"), cta: H.readiness.goVersions },
    ];
  }, [isAdmin, integSignals.data, hosts.data, versionCount.data, env]);

  const readinessDone = readinessItems.filter((x) => x.ready).length;
  const showReadiness =
    isAdmin &&
    !hideReadiness &&
    !integSignals.isLoading &&
    readinessItems.length > 0 &&
    readinessDone < readinessItems.length;

  // 节点健康蜂窝图与统计
  const alertNodeIds = useMemo(() => {
    const set = new Set<string>();
    for (const inc of incidents.data ?? []) {
      if ((inc.state === "open" || inc.state === "acknowledged") && inc.kind === "node") {
        set.add(inc.sourceId);
      }
    }
    return set;
  }, [incidents.data]);

  const hexSummary = useMemo(() => {
    const list = hosts.data ?? [];
    const counts: Record<string, number> = { ok: 0, warn: 0, err: 0, idle: 0 };
    const byGroup = new Map<string, HexItem[]>();
    for (const h of list) {
      let state = "idle";
      let why = H.nodes.whyIdle;
      const hasChannel = h.channelType === "agent" || h.channelType === "salt";
      const online = h.channelType === "agent" ? h.goNodeOnline : h.channelType === "salt" ? !!h.saltMasterId : false;
      if (!hasChannel) {
        state = "idle";
        why = H.nodes.whyIdle;
      } else if (!online) {
        state = "err";
        why = H.nodes.whyErr;
      } else if (h.goNodeId && alertNodeIds.has(h.goNodeId)) {
        state = "warn";
        why = H.nodes.whyWarn;
      } else {
        state = "ok";
        why = H.nodes.whyOk;
      }
      counts[state] = (counts[state] ?? 0) + 1;
      const groupKey = h.businessGroup || h.regionName || H.nodes.ungrouped;
      const arr = byGroup.get(groupKey) ?? [];
      arr.push({ id: h.id, state, name: h.hostName, ip: h.address, why });
      byGroup.set(groupKey, arr);
    }
    const groups: HexGroup[] = [...byGroup.entries()].map(([name, items]) => ({ key: name, name, items }));
    return { total: list.length, counts, groups };
  }, [hosts.data, alertNodeIds]);

  // 近 14 天趋势与近 7 天失败对比
  const trendStats = useMemo(() => {
    const days = overview.data?.days ?? [];
    const total14 = days.reduce((a, d) => a + d.total, 0);
    const done14 = days.reduce((a, d) => a + d.done, 0);
    const last7Failed = days.slice(-7).reduce((a, d) => a + d.failed, 0);
    const prev7Failed = days.slice(0, Math.max(0, days.length - 7)).reduce((a, d) => a + d.failed, 0);
    return {
      values: days.map((d) => d.total),
      startLabel: days[0]?.day.slice(5),
      endLabel: days[days.length - 1]?.day.slice(5),
      total14,
      done14,
      last7Failed,
      failedDelta: last7Failed - prev7Failed,
    };
  }, [overview.data]);

  // 待我处理 / 需要关注（最多 5 条）
  const attentionList = useMemo(() => {
    const items: {
      key: string;
      kind: string;
      tone: Tone;
      title: string;
      at: string;
      to: string;
    }[] = [];
    for (const ex of executions.data ?? []) {
      const manual = ex.status === "manual_intervention";
      items.push({
        key: `ex-${ex.id}`,
        kind: manual ? H.attention.kindManual : H.attention.kindExecution,
        tone: manual ? "error" : "warning",
        title: ex.name || ex.object,
        at: ex.startedAt,
        to: envHref(env, `ops/runs/${enc(ex.id)}`),
      });
    }
    for (const fp of business.data?.failedPrechecks ?? []) {
      items.push({
        key: `pre-${fp.id}`,
        kind: H.attention.kindPrecheck,
        tone: "warning",
        title: H.attention.precheckTitle(fp.product, fp.failedCount),
        at: fp.createdAt,
        to: envHref(env, "delivery/projects"),
      });
    }
    for (const inc of incidents.data ?? []) {
      if (inc.state !== "open") continue;
      items.push({
        key: `inc-${inc.id}`,
        kind: H.attention.kindIncident,
        tone: "error",
        title: inc.name,
        at: inc.lastSeen,
        to: envHref(env, "monitor/alerts"),
      });
    }
    return items.slice(0, 5);
  }, [executions.data, business.data, incidents.data, env]);

  const runningProjects = useMemo(
    () => (projects.data ?? []).filter((p) => !["accepted", "abandoned", "cancelled", "failed"].includes(p.status)).length,
    [projects.data],
  );

  const bm = business.data;
  const attentionTotal =
    (bm?.unconfirmedCount ?? 0) +
    (bm?.manualInterventionCount ?? 0) +
    (bm?.failedPrecheckCount ?? 0) +
    (bm?.openIncidentsCount ?? 0);
  const abnormalHosts = (hexSummary.counts.err ?? 0) + (hexSummary.counts.warn ?? 0);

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
            label={r.currentStep || H.projects.statuses[r.status] || r.status}
          />
        );
      },
    },
    {
      key: "status",
      title: H.projects.cols.status,
      width: 104,
      render: (_, r) => <StatusDot tone={projectTone(r.status)}>{H.projects.statuses[r.status] ?? r.status}</StatusDot>,
    },
    { key: "updated", title: H.projects.cols.updatedAt, width: 168, render: (_, r) => <Time value={r.updatedAt} /> },
  ];

  const toggleHexState = (st: string) =>
    setHiddenStates((prev) => (prev.includes(st) ? prev.filter((x) => x !== st) : [...prev, st]));

  return (
    <Stack>
      {showReadiness && (
        <Card>
          <CardHead
            title={H.readiness.title}
            sub={H.readiness.sub(readinessDone, readinessItems.length)}
            extra={
              <Button size="small" type="text" onClick={() => setHideReadiness(true)}>
                {H.readiness.collapse}
              </Button>
            }
          />
          <CardBody>
            <div className={s.readinessRow}>
              {readinessItems.map((it) => (
                <div key={it.key} className={s.readinessItem}>
                  <div className={s.readinessLeft}>
                    <span className={s.strong}>{it.label}</span>
                    <StatusDot tone={it.ready ? "success" : "warning"} small>
                      {it.ready ? H.readiness.ready : H.readiness.pending}
                    </StatusDot>
                  </div>
                  {!it.ready && (
                    <Link to={it.to} className={s.link}>
                      {it.cta}
                    </Link>
                  )}
                </div>
              ))}
            </div>
          </CardBody>
        </Card>
      )}

      <StatRow>
        <StatTile
          label={H.stats.runningProjects}
          value={canDelivery ? formatNumber(runningProjects) : msg.common.empty}
          unit={H.stats.unitProject}
          sub={canDelivery ? H.stats.projectsSub(projects.data?.length ?? 0) : msg.common.empty}
          to={canDelivery ? envHref(env, "delivery/projects") : undefined}
        />
        <StatTile
          label={canWriteAnything ? H.stats.attentionMine : H.stats.attentionReadOnly}
          value={bm ? formatNumber(attentionTotal) : msg.common.empty}
          unit={H.stats.unitItem}
          sub={
            bm ? (
              <Trend bad={attentionTotal > 0}>
                {H.stats.attentionSub(
                  bm.unconfirmedCount,
                  bm.manualInterventionCount,
                  bm.failedPrecheckCount,
                  bm.openIncidentsCount,
                )}
              </Trend>
            ) : (
              msg.common.empty
            )
          }
          to={canExecRead ? envHref(env, "ops/runs") : undefined}
        />
        <StatTile
          label={H.stats.failed7d}
          value={overview.data ? formatNumber(trendStats.last7Failed) : msg.common.empty}
          unit={H.stats.unitCount}
          sub={
            overview.data ? (
              <Trend bad={trendStats.failedDelta > 0}>{H.stats.failedCompare(trendStats.failedDelta)}</Trend>
            ) : (
              msg.common.empty
            )
          }
          to={canExecRead ? envHref(env, "ops/runs") : undefined}
        />
        <StatTile
          label={H.stats.abnormalHosts}
          value={canHosts ? formatNumber(abnormalHosts) : msg.common.empty}
          unit={H.stats.unitHost}
          sub={
            canHosts ? (
              <Trend bad={abnormalHosts > 0}>
                {H.stats.hostsSub(hexSummary.counts.err ?? 0, hexSummary.counts.warn ?? 0, hexSummary.total)}
              </Trend>
            ) : (
              msg.common.empty
            )
          }
          to={canHosts ? envHref(env, "assets/hosts") : undefined}
        />
      </StatRow>

      <div className={s.grid}>
        <div className={s.col}>
          <Card>
            <CardHead
              title={canWriteAnything ? H.attention.titleMine : H.attention.titleReadOnly}
              sub={attentionList.length > 0 ? String(attentionList.length) : undefined}
              extra={
                canExecRead && (
                  <Link to={envHref(env, "ops/runs")} className={s.link}>
                    {H.attention.viewAll}
                  </Link>
                )
              }
            />
            <div className={s.listWrap}>
              {attentionList.length === 0 ? (
                <EmptyState title={H.attention.emptyTitle} description={H.attention.emptyDesc} />
              ) : (
                attentionList.map((it) => (
                  <ListRow
                    key={it.key}
                    tone={it.tone}
                    icon={
                      it.tone === "error" ? (
                        <ShieldAlert size={16} aria-hidden />
                      ) : it.tone === "warning" ? (
                        <AlertTriangle size={16} aria-hidden />
                      ) : (
                        <CheckCircle2 size={16} aria-hidden />
                      )
                    }
                    title={
                      <>
                        <span className={s.strong}>{it.title}</span>{" "}
                        <StatusTag tone={it.tone} icon={false}>{it.kind}</StatusTag>
                      </>
                    }
                    meta={<Time value={it.at} />}
                    trail={
                      <Button size="small" onClick={() => navigate(it.to)}>
                        {canWriteAnything ? H.attention.handle : H.attention.view}
                      </Button>
                    }
                  />
                ))
              )}
            </div>
          </Card>

          <Card fill>
            <CardHead
              title={H.projects.title}
              extra={
                canDelivery && (
                  <Link to={envHref(env, "delivery/projects")} className={s.link}>
                    {H.projects.viewAll}
                  </Link>
                )
              }
              line
            />
            <DataTable<HomeProject>
              inset
              noFoot
              rowKey={(r) => r.id}
              columns={projectCols}
              data={(projects.data ?? []).slice(0, 8)}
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
          </Card>
        </div>

        <div className={s.col}>
          <Card>
            <CardHead
              title={H.trend.title}
              extra={
                overview.data && (
                  <span className={s.link}>{H.trend.summary(trendStats.total14, trendStats.done14)}</span>
                )
              }
            />
            <CardBody>
              {trendStats.values.length > 0 ? (
                <MiniBars
                  values={trendStats.values}
                  label={H.trend.aria}
                  startLabel={trendStats.startLabel}
                  endLabel={trendStats.endLabel}
                />
              ) : (
                <EmptyState title={H.trend.emptyTitle} />
              )}
            </CardBody>
          </Card>

          <Card fill>
            <CardHead
              title={H.nodes.title}
              sub={canHosts && hexSummary.total > 0 ? H.nodes.sub(hexSummary.total) : undefined}
              extra={
                canHosts && (
                  <Link to={envHref(env, "assets/hosts")} className={s.link}>
                    {H.nodes.viewAll}
                  </Link>
                )
              }
              line
            />
            <CardScroll>
              <CardBody className={s.hexWrap}>
                {hexSummary.total === 0 ? (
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
                      labels={H.nodes.states}
                    />
                    <HexGrid
                      mode="node"
                      groups={hexSummary.groups}
                      labels={H.nodes.states}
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
