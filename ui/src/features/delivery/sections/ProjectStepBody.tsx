// 交付工程步骤工作台右侧内容（DESIGN.md 7.3）：按当前步骤键渲染场景确认、脚本核对、现场规划、部署前检查、分层部署、服务调测和验收报告。
import { useMemo, useState } from "react";
import { Link, useNavigate } from "react-router";
import { Button, Checkbox, Form, Input, Segmented } from "antd";
import { msg } from "@/i18n";
import { DataTable, LOADED, RowActions, type Column } from "@/components/DataTable/DataTable";
import { CopyText, Duration, Mono, Person, Time } from "@/components/Display/Display";
import { HexGrid, HexLegend, hexSizeFor, type HexGroup } from "@/components/Hex/HexGrid";
import { Descriptions, KeyValueStrip } from "@/components/Info/Info";
import { HStack, SectionTitle, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { useConfirm } from "@/components/Overlay/Confirm";
import { FormDrawer, FormModal, ReasonModal } from "@/components/Overlay/Forms";
import { SegmentBar } from "@/components/Progress/Progress";
import { EmptyState } from "@/components/States/States";
import { StatusDot, Tag } from "@/components/Status/Status";
import { SearchInput } from "@/components/Toolbar/Toolbar";
import { envHref } from "@/lib/env";
import { useAction } from "@/lib/query/action";
import { enc } from "@/lib/request/client";
import {
  acceptanceReportUrl,
  deliveryKeys,
  executeProjectAction,
  generateProjectPlan,
  registerVersionArtifacts,
  registerVersionScripts,
  runSitePrecheck,
  signoffAcceptanceReport,
  updateProjectConfig,
  useAcceptanceReport,
  useLatestPrecheck,
  useLiveInventory,
  useProductVersion,
  useSitePlan,
  useVersionScripts,
  waivePrecheckItem,
  type DeliveryProject,
  type PlanItem,
  type PrecheckItem,
  type VersionScriptStatus,
} from "../api";
import { checkStatusTone, execStatusTone, findDownstreamServices, isPrecheckWaivable, planItemRemark, precheckStatusTone, tierOrder, verifyPassRate } from "../util";
import s from "../delivery.module.css";

const D = msg.delivery;

function countHexStates(groups: HexGroup[]): Record<string, number> {
  const counts: Record<string, number> = {};
  for (const g of groups) {
    for (const it of g.items) counts[it.state] = (counts[it.state] ?? 0) + 1;
  }
  return counts;
}

interface StepBodyProps {
  env: string;
  project: DeliveryProject;
  stepKey: string;
  canWrite: boolean;
  canExec: boolean;
  canRegisterScript: boolean;
}

export function ProjectStepBody({ env, project, stepKey, canWrite, canExec, canRegisterScript }: StepBodyProps) {
  if (stepKey === "scene_confirm") {
    return <SceneConfirmStep env={env} project={project} canWrite={canWrite} />;
  }
  if (stepKey === "version_scripts") {
    return <VersionScriptsStep env={env} project={project} canRegister={canRegisterScript} canWrite={canWrite} />;
  }
  if (stepKey === "site_plan_params") {
    return <SitePlanVerifyStep env={env} project={project} />;
  }
  if (stepKey === "precheck" || stepKey === "prepare") {
    return <PrecheckStep env={env} project={project} canWrite={canWrite} canExec={canExec} />;
  }
  if (stepKey === "verify") {
    return <VerifyStep env={env} project={project} canExec={canExec} />;
  }
  if (stepKey === "accept") {
    return <AcceptStep env={env} project={project} canExec={canExec} />;
  }
  return <DeployRunStep env={env} project={project} canExec={canExec} />;
}

// ───────────── 1. 场景确认 ─────────────

function SceneConfirmStep({ env, project, canWrite }: { env: string; project: DeliveryProject; canWrite: boolean }) {
  const version = useProductVersion(project.targetVersionId || undefined);
  const inventory = useLiveInventory(env, project.product, "", project.scenario === "rollback");
  const [search, setSearch] = useState("");
  const allNames = useMemo(() => (version.data?.services ?? []).map((sv) => sv.name), [version.data]);
  const [picked, setPicked] = useState<string[] | null>(null);
  const selected = picked ?? (project.selectedServices?.length ? project.selectedServices : allNames);

  const saveCfg = useAction((services: string[]) => updateProjectConfig(env, project.id, { selectedServices: services }), {
    invalidate: [deliveryKeys.project(env, project.id)],
    success: D.scene.saved,
  });
  const genPlan = useAction(() => generateProjectPlan(env, project.id), {
    invalidate: [deliveryKeys.project(env, project.id)],
    success: D.detail.actionDone.plan,
  });

  const grouped = useMemo(() => {
    const kw = search.trim().toLowerCase();
    const map = new Map<string, string[]>();
    for (const sv of version.data?.services ?? []) {
      if (kw && !sv.name.toLowerCase().includes(kw)) continue;
      const tier = sv.tier || "M2";
      const arr = map.get(tier) ?? [];
      arr.push(sv.name);
      map.set(tier, arr);
    }
    return [...map.entries()].sort((a, b) => tierOrder(a[0]) - tierOrder(b[0]));
  }, [version.data, search]);

  const toggle = (name: string) => {
    const set = new Set(selected);
    if (set.has(name)) set.delete(name);
    else set.add(name);
    setPicked([...set]);
  };

  if (project.scenario === "rollback") {
    const rows = (inventory.data ?? []).filter((it) => it.previousVersion);
    return (
      <VStack gap={16}>
        <Notice type="info">{D.scene.intro}</Notice>
        <DataTable
          columns={[
            { key: "svc", title: D.scene.rollbackCols.service, dataIndex: "serviceName" },
            { key: "cur", title: D.scene.rollbackCols.current, render: (_, r) => <Mono>{r.version}</Mono> },
            { key: "prev", title: D.scene.rollbackCols.target, render: (_, r) => <Mono>{r.previousVersion}</Mono> },
          ]}
          data={rows}
          rowKey={(r) => `${r.serviceName}:${r.targetKey}`}
          query={inventory}
          empty={{ title: D.scene.rollbackNone }}
        />
        {canWrite && !project.readOnly && (
          <HStack justify="end">
            <Button type="primary" loading={genPlan.isPending} onClick={() => void genPlan.mutateAsync()}>
              {D.detail.actions.plan}
            </Button>
          </HStack>
        )}
      </VStack>
    );
  }

  return (
    <VStack gap={16}>
      <Notice type="info">{D.scene.intro}</Notice>
      <HStack justify="between">
        <SearchInput value={search} onChange={setSearch} placeholder={D.scene.search} />
        <HStack>
          <span className={s.muted}>{D.scene.selected(selected.length, allNames.length)}</span>
          {!project.readOnly && canWrite && allNames.length > 0 && (
            <Button
              size="small"
              onClick={() => setPicked(selected.length === allNames.length ? [] : allNames)}
            >
              {D.scene.selectAll}
            </Button>
          )}
        </HStack>
      </HStack>

      {grouped.length === 0 ? (
        <EmptyState title={D.scene.noServices} />
      ) : (
        grouped.map(([tier, names]) => (
          <div key={tier} className={s.tierCard}>
            <HStack justify="between">
              <span className={s.strong}>{tier}</span>
              <span className={s.muted}>{D.scene.tierDesc[tier] ?? ""}</span>
            </HStack>
            <div className={s.tierGrid}>
              {names.map((name) => (
                <Checkbox
                  key={name}
                  disabled={project.readOnly || !canWrite || project.planFrozen}
                  checked={selected.includes(name)}
                  onChange={() => toggle(name)}
                >
                  {name}
                </Checkbox>
              ))}
            </div>
          </div>
        ))
      )}

      {canWrite && !project.readOnly && (
        <HStack justify="between">
          <span className={s.muted}>{D.scene.consequence(selected.length)}</span>
          <HStack>
            {!project.planFrozen && (
              <Button loading={saveCfg.isPending} onClick={() => void saveCfg.mutateAsync(selected)}>
                {D.scene.save}
              </Button>
            )}
            <Button type="primary" loading={genPlan.isPending} onClick={() => void genPlan.mutateAsync()}>
              {D.detail.actions.plan}
            </Button>
          </HStack>
        </HStack>
      )}
    </VStack>
  );
}

// ───────────── 2. 版本脚本与制品核对 ─────────────

function VersionScriptsStep({
  env,
  project,
  canRegister,
  canWrite,
}: {
  env: string;
  project: DeliveryProject;
  canRegister: boolean;
  canWrite: boolean;
}) {
  const scripts = useVersionScripts(env, project.targetVersionId || undefined, !!project.targetVersionId);

  const registerAll = useAction(() => registerVersionScripts(env, project.targetVersionId), {
    invalidate: [deliveryKeys.versionScripts(env, project.targetVersionId), deliveryKeys.project(env, project.id)],
    success: D.scripts.registeredAll,
  });
  const regArtifacts = useAction(() => registerVersionArtifacts(env, project.targetVersionId), {
    success: D.scripts.registeredArtifacts,
  });

  const cols: Column<VersionScriptStatus>[] = [
    { key: "name", title: D.scripts.cols.name, dataIndex: "scriptName" },
    { key: "svc", title: D.scripts.cols.service, dataIndex: "service" },
    { key: "type", title: D.scripts.cols.type, width: 100, render: (_, r) => <Tag>{r.type}</Tag> },
    { key: "sha", title: D.scripts.cols.digest, width: 170, render: (_, r) => <CopyText value={r.sha256} /> },
    {
      key: "st",
      title: D.scripts.cols.status,
      width: 180,
      render: (_, r) => (
        <HStack gap={4}>
          <StatusDot tone={r.status === "approved" ? "success" : r.status === "rejected" ? "error" : "warning"}>
            {D.scripts.status[r.status] ?? r.status}
          </StatusDot>
          {r.reusedExisting && <Tag>{D.scripts.reused}</Tag>}
          {r.changedFromPrev && <Tag>{D.scripts.changed}</Tag>}
        </HStack>
      ),
    },
  ];

  return (
    <VStack gap={16}>
      <Notice
        type="info"
        action={
          <HStack>
            {canWrite && project.targetVersionId && (
              <Button size="small" loading={regArtifacts.isPending} onClick={() => void regArtifacts.mutateAsync()}>
                {D.scripts.registerArtifacts}
              </Button>
            )}
            {canRegister && project.targetVersionId && !scripts.data?.allApproved && (
              <Button size="small" type="primary" loading={registerAll.isPending} onClick={() => void registerAll.mutateAsync()}>
                {D.scripts.registerAll}
              </Button>
            )}
          </HStack>
        }
      >
        {D.scripts.intro}
      </Notice>
      <DataTable<VersionScriptStatus>
        columns={cols}
        data={scripts.data?.items ?? []}
        rowKey={(r) => `${r.service}:${r.scriptName}`}
        query={scripts}
        empty={{ title: D.scene.noServices }}
      />
    </VStack>
  );
}

// ───────────── 3. 现场规划与参数核对 ─────────────

function SitePlanVerifyStep({ env, project }: { env: string; project: DeliveryProject }) {
  const plan = useSitePlan(env, project.product, project.targetVersionId, !!project.product || !!project.targetVersionId);
  const errors = plan.data?.validationErrors ?? [];

  return (
    <VStack gap={16}>
      <Notice
        type={errors.length > 0 ? "warning" : "success"}
        action={<Link to={envHref(env, "delivery/params")}>{D.sitePlan.openParams}</Link>}
      >
        {errors.length > 0 ? D.sitePlan.errors : D.sitePlan.allGood}
      </Notice>
      {errors.length > 0 && (
        <div className={s.tierCard}>
          {errors.map((e, i) => (
            <div key={i} className={s.errorText}>
              {e}
            </div>
          ))}
        </div>
      )}
      <DataTable
        columns={[
          { key: "svc", title: D.sitePlan.cols.service, dataIndex: "serviceName" },
          { key: "env", title: D.sitePlan.cols.target, width: 120, render: (_, r) => <Tag>{r.targetEnvironment}</Tag> },
          {
            key: "hosts",
            title: D.sitePlan.cols.hosts,
            render: (_, r) => ((r.hosts ?? []).length > 0 ? <Mono>{r.hosts.join(", ")}</Mono> : <span className={s.muted}>{D.sitePlan.noBinding}</span>),
          },
          { key: "rep", title: D.sitePlan.cols.replicas, width: 96, align: "right", dataIndex: "replicas" },
          { key: "port", title: D.sitePlan.cols.port, width: 96, align: "right", render: (_, r) => (r.port ? <Mono>{String(r.port)}</Mono> : msg.common.empty) },
        ]}
        data={plan.data?.bindings ?? []}
        rowKey={(r) => r.id || r.serviceName}
        query={plan}
        empty={{ title: D.sitePlan.noBinding }}
      />
    </VStack>
  );
}

// ───────────── 4. 部署前检查与计划预览 ─────────────

function PrecheckStep({
  env,
  project,
  canWrite,
  canExec,
}: {
  env: string;
  project: DeliveryProject;
  canWrite: boolean;
  canExec: boolean;
}) {
  const precheck = useLatestPrecheck(env, project.targetVersionId, !!project.targetVersionId);
  const [view, setView] = useState<"table" | "hex">("table");
  const [hidden, setHidden] = useState<string[]>([]);
  const [waiveItem, setWaiveItem] = useState<PrecheckItem | null>(null);

  const genPlan = useAction(() => generateProjectPlan(env, project.id), {
    invalidate: [deliveryKeys.project(env, project.id)],
    success: D.detail.actionDone.plan,
  });
  const runCheck = useAction(() => runSitePrecheck(env, project.targetVersionId), {
    invalidate: [deliveryKeys.precheck(env, project.targetVersionId), deliveryKeys.project(env, project.id)],
    success: D.precheck.ran,
  });
  const doWaive = useAction(
    ({ runId, itemId, reason }: { runId: string; itemId: string; reason: string }) => waivePrecheckItem(env, runId, itemId, reason),
    {
      invalidate: [deliveryKeys.precheck(env, project.targetVersionId), deliveryKeys.project(env, project.id)],
      success: D.precheck.waived,
      onSuccess: () => setWaiveItem(null),
    },
  );

  const items = useMemo(() => precheck.data?.items ?? [], [precheck.data]);
  const hexGroups = useMemo<HexGroup[]>(() => {
    const map = new Map<string, HexGroup>();
    for (const it of items) {
      const cat = D.precheck.category[it.category] ?? it.category;
      const g = map.get(cat) ?? { key: it.category, name: cat, items: [] };
      const st = it.status === "passed" || it.status === "waived" ? "ok" : it.status === "warning" ? "warn" : it.status === "failed" ? "err" : "idle";
      g.items.push({ id: it.id, state: st, name: it.targetHost || it.serviceName || it.checkName, why: it.message });
      map.set(cat, g);
    }
    return [...map.values()];
  }, [items]);

  const checkLabels = { ok: D.precheck.status.passed, warn: D.precheck.status.warning, err: D.precheck.status.failed, idle: D.precheck.status.pending };

  return (
    <VStack gap={16}>
      <Notice type="info">{D.precheck.intro}</Notice>

      <SectionTitle
        extra={
          canWrite && !project.readOnly ? (
            <Button size="small" loading={genPlan.isPending} onClick={() => void genPlan.mutateAsync()}>
              {D.detail.actions.plan}
            </Button>
          ) : undefined
        }
      >
        {D.precheck.planPreview}
      </SectionTitle>
      {project.planDigest && (
        <KeyValueStrip
          items={[
            { label: D.precheck.digest, value: <CopyText value={project.planDigest} /> },
            { label: D.run.facts.items, value: D.precheck.executable(project.summary?.executableItems ?? 0, project.summary?.skippedItems ?? 0) },
          ]}
        />
      )}
      {(project.rolloutPolicies ?? []).length > 0 && (
        <KeyValueStrip
          items={(project.rolloutPolicies ?? []).map((rp) => ({
            label: `${rp.serviceName} (${rp.tier})`,
            value: rp.summary,
          }))}
        />
      )}
      {(project.skippedRollbackDatabases ?? []).length > 0 && (
        <Notice type="error">{D.precheck.rollbackSkippedDBs(project.skippedRollbackDatabases ?? [])}</Notice>
      )}
      {(project.reinstallItems ?? []).length > 0 && (
        <Notice type="warning">{D.detail.reinstallNotice((project.reinstallItems ?? []).length, project.reinstallItems ?? [])}</Notice>
      )}
      {(project.warnings ?? []).map((w, idx) => (
        <Notice key={idx} type="warning">
          {w}
        </Notice>
      ))}
      <DataTable<PlanItem>
        columns={[
          { key: "seq", title: D.precheck.planCols.seq, width: 64, dataIndex: "seq" },
          { key: "tier", title: D.precheck.planCols.tier, width: 72, render: (_, r) => <Tag>{r.tier}</Tag> },
          { key: "svc", title: D.precheck.planCols.service, dataIndex: "serviceName" },
          { key: "tgt", title: D.precheck.planCols.target, render: (_, r) => <Mono>{r.targetKey}</Mono> },
          { key: "act", title: D.precheck.planCols.action, width: 92, render: (_, r) => <Tag>{D.run.action[r.action] ?? r.action}</Tag> },
          {
            key: "diff",
            title: D.precheck.planCols.diff,
            width: 148,
            render: (_, r) => ((r.diffCategories ?? []).length > 0 ? (r.diffCategories ?? []).join(msg.common.listSep) : msg.common.empty),
          },
          { key: "script", title: D.precheck.planCols.script, width: 150, render: (_, r) => (r.scriptName ? <Mono>{r.scriptName}</Mono> : msg.common.empty) },
          { key: "from", title: D.precheck.planCols.from, width: 108, render: (_, r) => (r.fromVersion ? <Mono>{r.fromVersion}</Mono> : msg.common.empty) },
          { key: "to", title: D.precheck.planCols.to, width: 108, render: (_, r) => (r.toVersion ? <Mono>{r.toVersion}</Mono> : msg.common.empty) },
          { key: "reason", title: D.precheck.planCols.reason, ellipsis: true, render: (_, r) => planItemRemark(r) || msg.common.empty },
        ]}
        data={project.planItems ?? []}
        rowKey={(r) => r.id}
        query={LOADED}
        empty={{ title: D.precheck.planEmpty, description: D.precheck.planEmptyDesc }}
      />

      <SectionTitle
        extra={
          <HStack>
            <Segmented
              size="small"
              value={view}
              onChange={(v) => setView(v as "table" | "hex")}
              options={[
                { value: "table", label: D.precheck.viewTable },
                { value: "hex", label: D.precheck.viewHex },
              ]}
            />
            {canExec && project.targetVersionId && !project.readOnly && (
              <Button size="small" type="primary" loading={runCheck.isPending} onClick={() => void runCheck.mutateAsync()}>
                {precheck.data ? D.precheck.rerun : D.precheck.run}
              </Button>
            )}
          </HStack>
        }
      >
        {D.precheck.results}
      </SectionTitle>

      {precheck.data && (
        <span className={s.muted}>
          {D.precheck.summary(precheck.data.passedCount, precheck.data.warningCount, precheck.data.failedCount, precheck.data.waivedCount)}
        </span>
      )}

      {!precheck.data ? (
        <EmptyState title={D.precheck.noRun} description={D.precheck.noRunDesc} />
      ) : view === "hex" ? (
        <VStack gap={12}>
          <HexLegend
            mode="check"
            counts={countHexStates(hexGroups)}
            hidden={hidden}
            labels={checkLabels}
            onToggle={(st) => setHidden((prev) => (prev.includes(st) ? prev.filter((x) => x !== st) : [...prev, st]))}
          />
          <HexGrid mode="check" groups={hexGroups} hidden={hidden} labels={checkLabels} ariaLabel={D.precheck.results} size={hexSizeFor(items.length)} />
        </VStack>
      ) : (
        <DataTable<PrecheckItem>
          columns={[
            { key: "host", title: D.precheck.cols.host, width: 150, render: (_, r) => (r.targetHost ? <Mono>{r.targetHost}</Mono> : msg.common.empty) },
            { key: "svc", title: D.precheck.cols.service, width: 140, render: (_, r) => r.serviceName || msg.common.empty },
            { key: "cat", title: D.precheck.cols.category, width: 130, render: (_, r) => D.precheck.category[r.category] ?? r.category },
            {
              key: "st",
              title: D.precheck.cols.status,
              width: 108,
              render: (_, r) => <StatusDot tone={precheckStatusTone(r.status)}>{D.precheck.status[r.status] ?? r.status}</StatusDot>,
            },
            { key: "msg", title: D.precheck.cols.message, dataIndex: "message", ellipsis: true },
            { key: "at", title: D.precheck.cols.checkedAt, width: 170, render: (_, r) => <Time value={r.checkedAt} /> },
            {
              key: "ops",
              title: D.precheck.cols.actions,
              width: 100,
              render: (_, r) =>
                r.status === "failed" && !isPrecheckWaivable(r) ? (
                  <span className={s.muted}>{D.precheck.nonWaivable}</span>
                ) : (
                  <RowActions
                    actions={[
                      canExec && r.status === "failed" && !project.readOnly && isPrecheckWaivable(r)
                        ? { key: "waive", label: D.precheck.waive, onClick: () => setWaiveItem(r) }
                        : false,
                    ]}
                  />
                ),
            },
          ]}
          data={items}
          rowKey={(r) => r.id}
          query={precheck}
          empty={{ title: D.precheck.noRun }}
        />
      )}
      <span className={s.muted}>{D.precheck.notCheckedNote}</span>

      <ReasonModal
        open={waiveItem !== null}
        title={waiveItem ? D.precheck.waiveTitle(waiveItem.checkName) : ""}
        placeholder={D.detail.reason}
        submitText={D.precheck.waive}
        submitting={doWaive.isPending}
        onClose={() => setWaiveItem(null)}
        onSubmit={(reason) => waiveItem && precheck.data && doWaive.mutateAsync({ runId: precheck.data.id, itemId: waiveItem.id, reason })}
      >
        <p>{D.detail.waiveBody}</p>
      </ReasonModal>
    </VStack>
  );
}

// ───────────── 5. 分层服务部署 ─────────────

function DeployRunStep({ env, project, canExec }: { env: string; project: DeliveryProject; canExec: boolean }) {
  const navigate = useNavigate();
  const [tier, setTier] = useState("ALL");
  const [view, setView] = useState<"table" | "hex">("table");
  const [hidden, setHidden] = useState<string[]>([]);
  const [reasonModal, setReasonModal] = useState<{
    action: "skip" | "waive" | "confirm-removed" | "reconcile" | "confirm-succeeded" | "abandon-item";
    item: PlanItem;
  } | null>(null);
  const [attemptsItem, setAttemptsItem] = useState<PlanItem | null>(null);

  const act = useAction(
    ({ action, planItemId, text }: { action: string; planItemId?: string; text?: string }) =>
      executeProjectAction(env, project.id, action, { planItemId, reason: text }),
    {
      invalidate: [deliveryKeys.project(env, project.id)],
      onSuccess: () => setReasonModal(null),
    },
  );

  const items = useMemo(() => project.planItems ?? [], [project.planItems]);
  const filtered = useMemo(() => (tier === "ALL" ? items : items.filter((i) => i.tier === tier)), [items, tier]);
  const summary = project.summary;

  const hexGroups = useMemo<HexGroup[]>(() => {
    const map = new Map<string, HexGroup>();
    for (const it of filtered) {
      const k = it.tier || "M2";
      const g = map.get(k) ?? { key: k, name: D.run.tier(k), items: [] };
      const st =
        it.executionStatus === "succeeded" || it.executionStatus === "success" || it.executionStatus === "waived"
          ? "ok"
          : it.executionStatus === "running" || it.executionStatus === "queued"
            ? "run"
            : it.executionStatus === "failed" || it.executionStatus === "dependency_failed"
              ? "err"
              : it.executionStatus === "skipped" || it.executionStatus === "cancelled" || it.executionStatus === "canceled"
                ? "skip"
                : "wait";
      g.items.push({ id: it.id, state: st, name: it.serviceName, ip: it.targetKey, why: planItemRemark(it) || undefined });
      map.set(k, g);
    }
    return [...map.values()].sort((a, b) => tierOrder(a.key) - tierOrder(b.key));
  }, [filtered]);

  const runLabels = { ok: D.run.legend.ok, run: D.run.legend.run, err: D.run.legend.fail, wait: D.run.legend.pending, skip: D.run.legend.cancel };

  return (
    <VStack gap={16}>
      {tier !== "ALL" && D.run.intro[tier] && <Notice type="info">{D.run.intro[tier]}</Notice>}
      <KeyValueStrip
        items={[
          { label: D.run.facts.mode, value: tier === "M3" ? D.run.mode.parallel : D.run.mode.serial },
          { label: D.run.facts.digest, value: <CopyText value={project.planDigest} /> },
          { label: D.run.facts.items, value: String(items.length) },
          { label: D.run.facts.attempts, value: String(items.reduce((a, i) => a + (i.attemptCount ?? 0), 0)) },
        ]}
      />
      {summary && (
        <SegmentBar
          total={summary.totalItems}
          parts={[
            { tone: "success", label: D.run.legend.ok, count: summary.succeededItems + summary.waivedItems },
            { tone: "processing", label: D.run.legend.run, count: summary.runningItems },
            { tone: "error", label: D.run.legend.fail, count: summary.failedItems },
            {
              tone: "neutral",
              label: D.run.legend.pending,
              count: Math.max(0, summary.totalItems - summary.succeededItems - summary.waivedItems - summary.runningItems - summary.failedItems),
            },
          ]}
        />
      )}

      <HStack justify="between">
        <Segmented
          size="small"
          value={tier}
          onChange={(v) => setTier(String(v))}
          options={[
            { value: "ALL", label: D.run.allTiers },
            { value: "M1", label: "M1" },
            { value: "M2", label: "M2" },
            { value: "M3", label: "M3" },
          ]}
        />
        <Segmented
          size="small"
          value={view}
          onChange={(v) => setView(v as "table" | "hex")}
          options={[
            { value: "table", label: D.precheck.viewTable },
            { value: "hex", label: D.precheck.viewHex },
          ]}
        />
      </HStack>

      {view === "hex" ? (
        <VStack gap={12}>
          <HexLegend
            mode="run"
            counts={countHexStates(hexGroups)}
            hidden={hidden}
            labels={runLabels}
            onToggle={(st) => setHidden((prev) => (prev.includes(st) ? prev.filter((x) => x !== st) : [...prev, st]))}
          />
          <HexGrid mode="run" groups={hexGroups} hidden={hidden} labels={runLabels} ariaLabel={D.run.allTiers} size={hexSizeFor(filtered.length)} />
        </VStack>
      ) : (
        <DataTable<PlanItem>
          columns={[
            { key: "seq", title: D.run.cols.seq, width: 64, dataIndex: "seq" },
            { key: "svc", title: D.run.cols.service, dataIndex: "serviceName" },
            { key: "tgt", title: D.run.cols.target, render: (_, r) => <Mono>{r.targetKey}</Mono> },
            { key: "act", title: D.run.cols.action, width: 88, render: (_, r) => <Tag>{D.run.action[r.action] ?? r.action}</Tag> },
            {
              key: "ex",
              title: D.run.cols.exec,
              width: 132,
              render: (_, r) => <StatusDot tone={execStatusTone(r.executionStatus)}>{D.run.exec[r.executionStatus] ?? r.executionStatus}</StatusDot>,
            },
            {
              key: "ck",
              title: D.run.cols.check,
              width: 112,
              render: (_, r) => <StatusDot tone={checkStatusTone(r.checkStatus)}>{D.run.check[r.checkStatus] ?? r.checkStatus}</StatusDot>,
            },
            { key: "dur", title: D.run.cols.duration, width: 96, render: (_, r) => <Duration seconds={r.durationMs ? Math.round(r.durationMs / 1000) : null} /> },
            { key: "remark", title: D.run.cols.remark, ellipsis: true, render: (_, r) => planItemRemark(r) || msg.common.empty },
            {
              key: "ops",
              title: D.run.cols.actions,
              width: 164,
              render: (_, r) => (
                <RowActions
                  actions={[
                    r.executionId ? { key: "log", label: D.run.log, onClick: () => navigate(envHref(env, `ops/runs/${enc(r.executionId ?? "")}`)) } : false,
                    (r.attempts?.length ?? 0) > 0
                      ? { key: "attempts", label: D.detail.attemptsAction, onClick: () => setAttemptsItem(r) }
                      : false,
                    canExec && !project.readOnly && (r.executionStatus === "unconfirmed" || r.executionStatus === "manual_intervention")
                      ? { key: "reconcile", label: D.detail.actions.reconcile, onClick: () => setReasonModal({ action: "reconcile", item: r }) }
                      : false,
                    canExec && !project.readOnly && (r.executionStatus === "unconfirmed" || r.executionStatus === "manual_intervention")
                      ? { key: "confirmSucceeded", label: D.detail.actions["confirm-succeeded"], onClick: () => setReasonModal({ action: "confirm-succeeded", item: r }) }
                      : false,
                    canExec && !project.readOnly && (r.executionStatus === "unconfirmed" || r.executionStatus === "manual_intervention")
                      ? { key: "abandonItem", label: D.detail.actions["abandon-item"], danger: true, onClick: () => setReasonModal({ action: "abandon-item", item: r }) }
                      : false,
                    canExec && !project.readOnly && r.action === "remove" && r.executionStatus === "pending_manual_confirm"
                      ? { key: "confirmRemoved", label: D.detail.actions["confirm-removed"], onClick: () => setReasonModal({ action: "confirm-removed", item: r }) }
                      : false,
                    canExec && !project.readOnly && project.status !== "running" && project.status !== "verifying" && r.action !== "skip" && (r.executionStatus === "pending" || r.executionStatus === "failed" || r.executionStatus === "cancelled" || r.executionStatus === "canceled")
                      ? { key: "skip", label: D.detail.actions.skip, onClick: () => setReasonModal({ action: "skip", item: r }) }
                      : false,
                    canExec && !project.readOnly && !r.waived && (r.executionStatus === "failed" || r.checkStatus === "failed")
                      ? { key: "waive", label: D.detail.actions.waive, onClick: () => setReasonModal({ action: "waive", item: r }) }
                      : false,
                  ]}
                />
              ),
            },
          ]}
          data={filtered}
          rowKey={(r) => r.id}
          query={LOADED}
          empty={{ title: D.run.empty, description: D.run.emptyDesc }}
        />
      )}

      <ReasonModal
        open={reasonModal !== null}
        title={
          reasonModal
            ? reasonModal.action === "skip"
              ? D.detail.skipTitle(reasonModal.item.serviceName)
              : reasonModal.action === "confirm-removed"
                ? D.detail.confirmRemovedTitle(reasonModal.item.serviceName, reasonModal.item.targetKey)
                : reasonModal.action === "reconcile"
                  ? D.detail.reconcileTitle(reasonModal.item.serviceName, reasonModal.item.targetKey)
                  : reasonModal.action === "confirm-succeeded"
                    ? D.detail.confirmSucceededTitle(reasonModal.item.serviceName, reasonModal.item.targetKey)
                    : reasonModal.action === "abandon-item"
                      ? D.detail.abandonItemTitle(reasonModal.item.serviceName, reasonModal.item.targetKey)
                      : D.detail.waiveTitle(reasonModal.item.serviceName)
            : ""
        }
        placeholder={D.detail.reason}
        submitText={reasonModal ? D.detail.actions[reasonModal.action] : msg.common.ok}
        danger={reasonModal?.action === "abandon-item"}
        submitting={act.isPending}
        onClose={() => setReasonModal(null)}
        onSubmit={(text) => reasonModal && act.mutateAsync({ action: reasonModal.action, planItemId: reasonModal.item.id, text })}
      >
        {reasonModal?.action === "skip" && (() => {
          const downstream = findDownstreamServices(items, reasonModal.item.serviceName);
          return (
            <VStack gap={8}>
              <p>{D.detail.skipBody}</p>
              {downstream.length > 0 && (
                <Notice type="warning">{D.detail.skipDownstreamWarn(downstream)}</Notice>
              )}
            </VStack>
          );
        })()}
        {reasonModal?.action === "waive" && <p>{D.detail.waiveBody}</p>}
        {reasonModal?.action === "confirm-removed" && <p>{D.detail.confirmRemovedBody}</p>}
        {reasonModal?.action === "reconcile" && <p>{D.detail.reconcileBody}</p>}
        {reasonModal?.action === "confirm-succeeded" && <p>{D.detail.confirmSucceededBody}</p>}
        {reasonModal?.action === "abandon-item" && <p>{D.detail.abandonItemBody}</p>}
      </ReasonModal>

      <FormDrawer
        open={attemptsItem !== null}
        title={attemptsItem ? D.detail.attemptsTitle(attemptsItem.serviceName, attemptsItem.targetKey) : ""}
        onClose={() => setAttemptsItem(null)}
        onSubmit={() => setAttemptsItem(null)}
        readOnly
      >
        <DataTable
          columns={[
            { key: "no", title: D.detail.attemptCols.no, width: 84, render: (_, a) => D.detail.attemptNoLabel(a.attemptNo) },
            {
              key: "st",
              title: D.detail.attemptCols.status,
              width: 112,
              render: (_, a) => <StatusDot tone={execStatusTone(a.status)}>{D.run.exec[a.status] ?? a.status}</StatusDot>,
            },
            { key: "start", title: D.detail.attemptCols.startedAt, width: 160, render: (_, a) => <Time value={a.startedAt} /> },
            { key: "end", title: D.detail.attemptCols.finishedAt, width: 160, render: (_, a) => <Time value={a.finishedAt} /> },
            { key: "msg", title: D.detail.attemptCols.message, ellipsis: true, render: (_, a) => a.message || msg.common.empty },
          ]}
          data={attemptsItem?.attempts ?? []}
          rowKey={(a) => String(a.attemptNo)}
          query={LOADED}
          empty={{ title: msg.common.empty }}
        />
      </FormDrawer>
    </VStack>
  );
}

// ───────────── 6. 服务调测 ─────────────

function VerifyStep({ env, project, canExec }: { env: string; project: DeliveryProject; canExec: boolean }) {
  const verify = useAction(() => executeProjectAction(env, project.id, "verify"), {
    invalidate: [deliveryKeys.project(env, project.id)],
    success: D.detail.actionDone.verify,
  });

  const items = useMemo(() => project.planItems ?? [], [project.planItems]);
  const rate = verifyPassRate(project.summary) ?? msg.common.empty;

  return (
    <VStack gap={16}>
      <Notice
        type="info"
        action={
          <HStack>
            <Link to={envHref(env, "delivery/service-catalog")}>{D.run.configureChecks}</Link>
            {canExec && !project.readOnly && (
              <Button size="small" type="primary" loading={verify.isPending} onClick={() => void verify.mutateAsync()}>
                {D.detail.actions.verify}
              </Button>
            )}
          </HStack>
        }
      >
        {D.verify.intro}
      </Notice>

      <KeyValueStrip
        items={[
          { label: D.verify.passRate, value: rate },
          { label: D.accept.summary.checksPassed, value: String(project.summary?.checksPassed ?? 0) },
          { label: D.accept.summary.checksFailed, value: String(project.summary?.checksFailed ?? 0) },
          { label: D.accept.summary.checksUnconfigured, value: String(project.summary?.checksUnconfigured ?? 0) },
        ]}
      />

      <DataTable<PlanItem>
        columns={[
          { key: "svc", title: D.run.cols.service, dataIndex: "serviceName" },
          { key: "tgt", title: D.run.cols.target, render: (_, r) => <Mono>{r.targetKey}</Mono> },
          {
            key: "ck",
            title: D.run.cols.check,
            width: 130,
            render: (_, r) => <StatusDot tone={checkStatusTone(r.checkStatus)}>{D.run.check[r.checkStatus] ?? r.checkStatus}</StatusDot>,
          },
          { key: "err", title: D.run.cols.remark, ellipsis: true, render: (_, r) => planItemRemark(r) || msg.common.empty },
        ]}
        data={items}
        rowKey={(r) => r.id}
        query={LOADED}
        empty={{ title: D.run.empty }}
      />
    </VStack>
  );
}

// ───────────── 7. 验收报告与签收 ─────────────

function AcceptStep({ env, project, canExec }: { env: string; project: DeliveryProject; canExec: boolean }) {
  const confirm = useConfirm();
  const [signOpen, setSignOpen] = useState(false);
  const [signForm] = Form.useForm<{ signedBy: string; note?: string }>();
  const report = useAcceptanceReport(env, project.id, project.status === "accepted" || !!project.acceptanceReportId);

  const accept = useAction(() => executeProjectAction(env, project.id, "accept"), {
    invalidate: [deliveryKeys.project(env, project.id), deliveryKeys.report(env, project.id), deliveryKeys.projects(env)],
    success: D.detail.actionDone.accept,
  });
  const sign = useAction((v: { signedBy: string; note?: string }) => signoffAcceptanceReport(env, project.id, v), {
    invalidate: [deliveryKeys.report(env, project.id), deliveryKeys.envLedger(env)],
    success: D.accept.signed,
    onSuccess: () => setSignOpen(false),
  });

  const sum = project.summary;
  const canAccept = !!sum?.canAccept && canExec && !project.readOnly && project.status !== "accepted";

  return (
    <VStack gap={16}>
      <Notice type={sum?.canAccept || project.status === "accepted" ? "success" : "warning"}>
        {sum?.acceptBlocker && project.status !== "accepted" ? D.accept.blocker(sum.acceptBlocker) : D.accept.intro}
      </Notice>

      {sum && (
        <div className={s.statStrip}>
          <div className={s.statCell}><span className={s.muted}>{D.accept.summary.total}</span><span className={s.statNum}>{sum.totalItems}</span></div>
          <div className={s.statCell}><span className={s.muted}>{D.accept.summary.succeeded}</span><span className={s.statNum}>{sum.succeededItems}</span></div>
          <div className={s.statCell}><span className={s.muted}>{D.accept.summary.failed}</span><span className={s.statNum}>{sum.failedItems}</span></div>
          <div className={s.statCell}><span className={s.muted}>{D.accept.summary.waived}</span><span className={s.statNum}>{sum.waivedItems}</span></div>
          <div className={s.statCell}><span className={s.muted}>{D.accept.summary.checksPassed}</span><span className={s.statNum}>{sum.checksPassed}</span></div>
        </div>
      )}

      {canAccept && (
        <HStack justify="end">
          <Button
            type="primary"
            loading={accept.isPending}
            onClick={() =>
              void confirm({
                title: D.accept.acceptTitle(project.name),
                content: D.accept.acceptBody,
                okText: D.accept.accept,
                onOk: () => accept.mutateAsync(),
              })
            }
          >
            {D.accept.accept}
          </Button>
        </HStack>
      )}

      {report.data && (
        <div className={s.tierCard}>
          <SectionTitle
            extra={
              <HStack>
                <Button size="small" onClick={() => window.open(acceptanceReportUrl(env, project.id, "json"), "_blank", "noopener,noreferrer")}>
                  {D.accept.exportJson}
                </Button>
                <Button size="small" onClick={() => window.open(acceptanceReportUrl(env, project.id, "xlsx"), "_blank", "noopener,noreferrer")}>
                  {D.accept.exportXlsx}
                </Button>
                <Button size="small" onClick={() => window.open(acceptanceReportUrl(env, project.id, "pdf"), "_blank", "noopener,noreferrer")}>
                  {D.accept.exportPdf}
                </Button>
                {canExec && !report.data.signedBy && (
                  <Button size="small" type="primary" onClick={() => setSignOpen(true)}>
                    {D.accept.signoff}
                  </Button>
                )}
              </HStack>
            }
          >
            {D.accept.report}
          </SectionTitle>
          <Descriptions
            items={[
              { label: D.accept.reportDigest, value: <CopyText value={report.data.reportDigest} /> },
              { label: D.accept.acceptedBy, value: <Person name={report.data.acceptedBy} /> },
              { label: D.accept.acceptedAt, value: <Time value={report.data.acceptedAt} /> },
              { label: D.accept.signedBy, value: report.data.signedBy ? <StatusDot tone="success">{report.data.signedBy}</StatusDot> : D.ledger.notSigned },
            ]}
          />
        </div>
      )}

      {(project.waivers ?? []).length > 0 && (
        <>
          <SectionTitle>{D.accept.waivers}</SectionTitle>
          <DataTable
            columns={[
              { key: "step", title: D.accept.waiverCols.step, dataIndex: "stepKey", width: 140 },
              { key: "item", title: D.accept.waiverCols.item, render: (_, r) => <Mono>{r.planItemId || msg.common.empty}</Mono>, width: 150 },
              { key: "reason", title: D.accept.waiverCols.reason, dataIndex: "reason" },
              { key: "actor", title: D.accept.waiverCols.actor, width: 120, render: (_, r) => <Person name={r.actorName || r.actorId} /> },
              { key: "at", title: D.accept.waiverCols.at, width: 170, render: (_, r) => <Time value={r.createdAt} /> },
            ]}
            data={project.waivers ?? []}
            rowKey={(r) => r.id}
            query={LOADED}
            empty={{ title: msg.common.empty }}
          />
        </>
      )}

      <FormModal
        open={signOpen}
        title={D.accept.signoff}
        submitText={D.accept.signoff}
        submitting={sign.isPending}
        onClose={() => setSignOpen(false)}
        onSubmit={async () => {
          const v = await signForm.validateFields();
          await sign.mutateAsync(v);
        }}
      >
        <Form form={signForm} layout="vertical">
          <Form.Item name="signedBy" label={D.accept.signedBy} rules={[{ required: true, message: D.accept.signedByRequired }]}>
            <Input />
          </Form.Item>
          <Form.Item name="note" label={D.accept.signoffNote}>
            <Input.TextArea rows={3} />
          </Form.Item>
        </Form>
      </FormModal>
    </VStack>
  );
}
