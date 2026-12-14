// 交付工程步骤工作台右侧内容（DESIGN.md 7.3）：按当前步骤键渲染场景确认、脚本核对、现场规划、部署前检查、分层部署、服务调测和验收报告。
import { useEffect, useId, useMemo, useState } from "react";
import { Link, useNavigate, useSearchParams } from "react-router";
import { Button, Checkbox, Form, Input, Segmented } from "antd";
import { msg } from "@/i18n";
import { DataTable, LOADED, RowActions, type Column, TIME_WIDTH } from "@/components/DataTable/DataTable";
import { CopyText, Duration, Mono, PathText, Person, Time } from "@/components/Display/Display";
import { HexGrid, HexLegend, hexSizeFor, hexStates, type HexGroup } from "@/components/Hex/HexGrid";
import { Descriptions, KeyValueStrip } from "@/components/Info/Info";
import { HStack, SectionTitle, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { useConfirm } from "@/components/Overlay/Confirm";
import { FormDrawer, FormModal, ReasonModal } from "@/components/Overlay/Forms";
import { SegmentBar } from "@/components/Progress/Progress";
import { EmptyState, ErrorState } from "@/components/States/States";
import { StatusDot, Tag } from "@/components/Status/Status";
import { SearchInput } from "@/components/Toolbar/Toolbar";
import { envHref } from "@/lib/env";
import { outsideDependencies, type ProjectScope } from "../projectScope";
import L from "../planMessages.json";
import { useProjectAction } from "../projectActions";
import { VersionPrecheck } from "./VersionPrecheck";
import { enc } from "@/lib/request/client";
import {
  acceptanceReportUrl,
  deliveryKeys,
  executeProjectAction,
  registerVersionArtifacts,
  registerVersionScripts,
  signoffAcceptanceReport,
  useAcceptanceReport,
  useLiveInventory,
  useRemovalEligibility,
  useProductVersion,
  useSitePlan,
  useVersionScripts,
  type DeliveryProject,
  type PlanItem,
  type VersionScriptStatus,
} from "../api";
import {
  acceptanceVersion, awaitingManualRemoval, checkStatusTone, execStatusTone, findDownstreamServices, findStepNode, projectAllows, projectPrechecks, projectReadOnly,
  planProgress, planRows, tierOrder, verifyPassRate, type PlanRow,
} from "../util";
import s from "../delivery.module.css";

const D = msg.delivery;

interface StepBodyProps {
  scope: ProjectScope;
  env: string;
  project: DeliveryProject;
  stepKey: string;
  requestedItem?: string;
  canWrite: boolean;
  canExec: boolean;
  canRegisterScript: boolean;
}

export function ProjectStepBody({ scope, env, project, stepKey, requestedItem, canWrite, canExec, canRegisterScript }: StepBodyProps) {
  const writable = !projectReadOnly(project);
  if (stepKey === "scene_confirm") {
    return <SceneConfirmStep scope={scope} env={env} project={project} canWrite={canWrite && projectAllows(project, "plan")} />;
  }
  if (stepKey === "version_scripts") {
    return <VersionScriptsStep env={env} project={project} canRegister={canRegisterScript && writable} canWrite={canWrite && writable} />;
  }
  if (stepKey === "site_plan_params") {
    return <SitePlanVerifyStep env={env} project={project} />;
  }
  if (stepKey === "precheck" || stepKey === "prepare") {
    return <PrecheckStep scope={scope} env={env} project={project} canWrite={canWrite} canExec={canExec} />;
  }
  if (stepKey === "verify") {
    return <VerifyStep env={env} project={project} canExec={canExec} />;
  }
  if (stepKey === "accept") {
    return <AcceptStep env={env} project={project} canExec={canExec} />;
  }
  return <DeployRunStep checking={stepKey === "execute" && project.scenario === "dialingTest"} env={env} project={project} canExec={canExec} requestedItem={requestedItem} />;
}

// ───────────── 1. 场景确认 ─────────────

function SceneConfirmStep({ env, project, canWrite, scope }: Pick<StepBodyProps, "env" | "project" | "canWrite" | "scope">) {
  const rollback = project.scenario === "rollback";
  const version = useProductVersion(rollback && project.targetVersion ? undefined : project.targetVersionId || undefined);
  const inventory = useLiveInventory(env, project.product, "", rollback && !projectReadOnly(project));
  const [search, setSearch] = useState("");
  const allNames = useMemo(() => (version.data?.services ?? []).map((sv) => sv.name), [version.data]);
  const saved = project.selectedServices;
  const selected = scope.draft ?? (saved?.length ? saved : allNames);
  const editable = canWrite && !project.readOnly && !project.planFrozen;
  const hasAll = allNames.length > 0 && allNames.every(name => selected.includes(name));
  const missing = outsideDependencies((version.data?.services ?? []).filter(sv => selected.includes(sv.name))
    .map(sv => ({ serviceName: sv.name, dependsOn: sv.dependsOn })));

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
    scope.select([...set]);
  };

  if (rollback && projectReadOnly(project)) {
    return (
      <DataTable
        columns={[
          { key: "svc", title: D.scene.rollbackCols.service, dataIndex: "serviceName" },
          { key: "tgt", title: D.run.cols.target, priority: 1, render: (_, r) => <PathText value={r.target} /> },
          { key: "cur", title: D.precheck.planCols.from, width: 120, priority: 1, render: (_, r) => <Mono>{r.fromVersion || msg.common.empty}</Mono> },
          { key: "to", title: D.scene.rollbackCols.target, width: 120, priority: 1, render: (_, r) => <Mono>{r.targetVersion || msg.common.empty}</Mono> },
          planNote,
        ]}
        data={planRows(project)}
        rowKey={(r) => r.id}
        query={LOADED}
        empty={{ title: D.precheck.planEmpty }}
      />
    );
  }
  if (rollback) {
    // 工程可指定跨版本回滚。默认回滚已生成计划时按服务和目标匹配，避免混版主机相互借用版本。
    const instanceKey = (it: Pick<PlanItem, "serviceName" | "targetKey">) => JSON.stringify([it.serviceName, it.targetKey]);
    const planned = new Map(planRows(project)
      .filter((it) => it.action === "rollback" && it.toVersion)
      .map((it) => [instanceKey(it), it.toVersion]));
    const explicit = project.targetVersion || (project.targetVersionId && version.data?.version);
    const rows = (inventory.data ?? []).map((it) => ({
      ...it,
      rollbackTo: explicit || planned.get(instanceKey(it)) || (project.targetVersionId ? msg.common.empty : it.previousVersion),
    })).filter((it) => it.rollbackTo);
    return (
      <VStack gap={16}>
        <Notice type="info">{D.scene.rollbackIntro}</Notice>
        <DataTable
          columns={[
            { key: "svc", title: D.scene.rollbackCols.service, dataIndex: "serviceName" },
            { key: "tgt", title: D.run.cols.target, priority: 1, ellipsis: false, render: (_, r) => <PathText value={r.targetKey} /> },
            { key: "cur", title: D.scene.rollbackCols.current, width: 120, priority: 1, render: (_, r) => <Mono>{r.version}</Mono> },
            { key: "to", title: D.scene.rollbackCols.target, width: 120, priority: 1, render: (_, r) => <Mono>{r.rollbackTo}</Mono> },
          ]}
          data={rows}
          rowKey={instanceKey}
          query={inventory}
          empty={{ title: D.scene.rollbackNone }}
        />
        {canWrite && !project.readOnly && (
          <HStack justify="end">
            <Button type="primary" loading={scope.generating} disabled={scope.blocked} onClick={scope.plan}>
              {D.detail.actions.plan}
            </Button>
          </HStack>
        )}
      </VStack>
    );
  }

  return (
    <VStack gap={16}>
      <Notice type="info">{D.scene.intro}{!saved?.length && scope.draft === null && <div>{L.defaultScope}</div>}</Notice>
      {scope.notice && <Notice type={scope.error ? "error" : "info"}
        action={editable && !scope.busy && <Button size="small" onClick={() => scope.select(null)}>{L.restore}</Button>}>
        {scope.notice}
      </Notice>}
      {missing.length > 0 && !projectReadOnly(project) && <Notice type="warning" title={L.missingDraft}>
        {missing.map(({ name, deps }) => <div key={name}>{name} {L.requires} {deps.join(msg.common.listSep)}</div>)}
      </Notice>}
      <HStack justify="between">
        <SearchInput value={search} onChange={setSearch} placeholder={D.scene.search} />
        <HStack>
          <span className={s.muted}>{D.scene.selected(selected.length, allNames.length)}</span>
          {editable && allNames.length > 0 && (
            <Button
              size="small"
              disabled={scope.busy}
              onClick={() => scope.select(hasAll ? [] : allNames)}
            >
              {hasAll ? L.clearAll : D.scene.selectAll}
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
                  disabled={!editable || scope.busy}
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
          <span className={s.muted}>{selected.length > 0 && D.scene.consequence(selected.length)}</span>
          <HStack>
            {editable && allNames.length > 0 && (
              <Button loading={scope.saving} disabled={!selected.length || scope.busy} onClick={() => scope.persist(selected)}>
                {D.scene.save}
              </Button>
            )}
            <Button type="primary" loading={scope.generating} disabled={scope.blocked} onClick={scope.plan}>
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

  const registerAll = useProjectAction(env, project.id, () => registerVersionScripts(env, project.targetVersionId), {
    invalidate: [deliveryKeys.versionScripts(env, project.targetVersionId)],
    success: D.scripts.registeredAll,
  });
  const regArtifacts = useProjectAction(env, project.id, () => registerVersionArtifacts(env, project.targetVersionId), {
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
              <Button size="small" loading={regArtifacts.isPending} onClick={() => regArtifacts.mutate()}>
                {D.scripts.registerArtifacts}
              </Button>
            )}
            {canRegister && project.targetVersionId && !scripts.data?.allApproved && (
              <Button size="small" type="primary" loading={registerAll.isPending} onClick={() => registerAll.mutate()}>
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

function PlanWarnings({ project }: { project: DeliveryProject }) {
  const databases = [...new Set(project.skippedRollbackDatabases)];
  return (
    <>
      {databases.length > 0 && <Notice type="error">{D.precheck.rollbackSkippedDBs(databases)}</Notice>}
      {[...new Set(project.warnings)].map((w) => <Notice key={w} type="warning">{w}</Notice>)}
    </>
  );
}

function checkResult(item: PlanItem) {
  // 跳过项和已下线实例由后端直接置 passed，没有实际调测。
  if (item.action === "skip" || item.action === "remove") return msg.common.empty;
  return <StatusDot tone={checkStatusTone(item.checkStatus)}>{D.run.check[item.checkStatus] ?? item.checkStatus}</StatusDot>;
}

const planColumns: Column<PlanRow>[] = [
  { key: "svc", title: D.run.cols.service, width: 136, dataIndex: "serviceName" },
  { key: "tgt", title: D.run.cols.target, width: 108, priority: 1, ellipsis: false, render: (_, r) => <PathText value={r.target} /> },
  { key: "planAction", title: D.run.cols.action, width: 80, priority: 1, render: (_, r) => <Tag>{r.actionLabel}</Tag> },
  { key: "ex", title: D.run.cols.exec, width: 140, priority: 1, render: (_, r) => <StatusDot tone={r.tone}>{r.label}</StatusDot> },
];

// 下线项的版本和脚本始终和主机一起保留，不能依赖窄栏会收起的版本列。
const planNote: Column<PlanRow> = {
  key: "remark", title: D.run.cols.remark, priority: 1, width: 160,
  render: (_, r) => r.source || (r.action === "skip" && r.status === "skipped") ? (
    <span className={s.planNote}>
      {r.source && <PathText value={r.source} />}
      {r.source && r.remark && msg.common.titleSep}
      {r.remark && <span>{r.remark}</span>}
    </span>
  ) : r.remark || msg.common.empty,
};

function PrecheckStep({ env, project, canWrite, canExec, scope }: Pick<StepBodyProps, "env" | "project" | "canWrite" | "canExec" | "scope">) {
  const readOnly = projectReadOnly(project);
  // 现场检查与单项豁免属于 site 接口，工程尚未具备 start 时也需要能做检查。
  const canCheck = !scope.blocked && canExec && ["plan", "replan", "start", "retry"].some((action) => projectAllows(project, action));
  const { targets, missing } = projectPrechecks(project);
  // latest 只能说明上次的检查情况。有效期和输入变化由工程门控判定，不在浏览器里计算。
  const gate = findStepNode(project.stepTree ?? [], "precheck") ?? findStepNode(project.stepTree ?? [], "prepare");
  const rows = useMemo(() => planRows(project), [project]);
  const unchanged = rows.filter((r) => r.status === "unchanged").length;
  const skipped = rows.filter((r) => r.status === "skipped").length;

  return (
    <VStack gap={16}>
      {canCheck && !missing.length && targets.length > 0 && <Notice type="info">{D.precheck.intro}</Notice>}

      {!readOnly && !project.selectedServices?.length && scope.draft === null && project.scenario !== "rollback" &&
        <Notice>{L.defaultScope}</Notice>}
      <SectionTitle
        extra={
          canWrite && projectAllows(project, "plan") ? (
            <Button size="small" loading={scope.generating} disabled={scope.blocked} onClick={scope.plan}>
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
            { label: D.precheck.executable, value: project.summary?.executableItems ?? rows.filter((r) => r.action !== "skip" && r.action !== "check").length },
            { label: D.run.action.skip, value: unchanged },
            { label: D.run.exec.skipped, value: skipped },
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
      <PlanWarnings project={project} />
      {(project.reinstallItems ?? []).length > 0 && (
        <Notice type="warning">{D.detail.reinstallNotice((project.reinstallItems ?? []).length, project.reinstallItems ?? [])}</Notice>
      )}
      <DataTable<PlanRow>
        columns={[
          ...planColumns,
          { key: "dependencies", title: L.dependency, priority: 1, ellipsis: false, width: 136,
            render: (_, r) => [...new Set(r.dependsOn)].join(msg.common.listSep) || msg.common.empty },
          { key: "seq", title: D.precheck.planCols.seq, width: 68, dataIndex: "seq" },
          { key: "tier", title: D.precheck.planCols.tier, width: 80, render: (_, r) => <Tag>{r.tier}</Tag> },
          {
            key: "diff",
            title: D.precheck.planCols.diff,
            width: 148,
            priority: 3,
            render: (_, r) => ((r.diffCategories ?? []).length > 0 ? (r.diffCategories ?? []).join(msg.common.listSep) : msg.common.empty),
          },
          { key: "script", title: D.precheck.planCols.script, width: 150, ellipsis: false, render: (_, r) => <PathText value={r.scriptName} /> },
          { key: "from", title: D.precheck.planCols.from, width: 108, render: (_, r) => <Mono>{r.fromVersion || msg.common.empty}</Mono> },
          { key: "to", title: D.precheck.planCols.to, width: 108, render: (_, r) => <Mono>{r.targetVersion || msg.common.empty}</Mono> },
          { ...planNote, title: D.precheck.planCols.reason },
        ]}
        data={rows}
        rowKey={(r) => r.id}
        query={LOADED}
        empty={{ title: D.precheck.planEmpty, description: readOnly ? undefined : D.precheck.planEmptyDesc }}
      />

      {!readOnly && project.scenario === "rollback" && !missing.length && !targets.length && rows.length > 0 && (
        <Notice type="info">{D.precheck.noTargets}</Notice>
      )}
      {!readOnly && targets.map((target, index) => (
        <VersionPrecheck
          key={target.versionId}
          env={env}
          projectId={project.id}
          versionId={target.versionId}
          label={D.precheck.versionResults(target.version, index + 1, targets.length)}
          blocked={!!gate?.gateReason && !gate.gateSatisfied && (targets.length === 1 || gate.gateReason.includes(msg.common.withNote("", target.versionId)))}
          canExec={canCheck && !missing.length}
        />
      ))}
      {!readOnly && targets.length > 0 && <span className={s.muted}>{D.precheck.notCheckedNote}</span>}
    </VStack>
  );
}

// ───────────── 5. 分层服务部署 ─────────────

function DeployRunStep({ env, project, canExec, requestedItem, checking }: Pick<StepBodyProps, "env" | "project" | "canExec" | "requestedItem"> & { checking: boolean }) {
  const [, setParams] = useSearchParams();
  const marker = useId();
  const navigate = useNavigate();
  const [tier, setTier] = useState("ALL");
  const [view, setView] = useState<"table" | "hex">("table");
  const [hidden, setHidden] = useState<string[]>([]);
  type ItemAction = "skip" | "waive" | "confirm-removed" | "reconcile" | "confirm-succeeded" | "abandon-item";
  const [requested, setReasonModal] = useState<{ action: ItemAction; item: PlanItem } | null>(null);
  const [attemptsItem, setAttemptsItem] = useState<PlanItem | null>(null);

  const act = useProjectAction(env, project.id,
    ({ action, planItemId, text }: { action: string; planItemId?: string; text?: string }) =>
      executeProjectAction(env, project.id, action, { planItemId, reason: text }),
    {
      onSuccess: () => setReasonModal(null),
    },
  );

  const items = useMemo(() => planRows(project), [project]);
  const filtered = useMemo(() => (tier === "ALL" ? items : items.filter((i) => i.tier === tier)), [items, tier]);
  const checks = useCheckView(checking ? filtered : noChecks);
  const progress = useMemo(() => planProgress(filtered), [filtered]);
  const manualOnly = awaitingManualRemoval(project);
  const manual = (r: PlanItem) => r.action === "remove" && r.targetKind === "host" && !r.scriptName && !r.waived &&
    r.executionStatus === "pending_manual_confirm" && r.envId === env && r.projectId === project.id;
  const row = requestedItem && canExec && !projectReadOnly(project) && project.envId === env
    ? items.find((r) => r.id === requestedItem && manual(r)) : undefined;
  const eligibility = useRemovalEligibility(env, project.id, row);
  const selected = eligibility.data && !eligibility.error && !eligibility.isFetching ? row : undefined;
  const visible = selected && view === "table" && (tier === "ALL" || selected.tier === tier);
  useEffect(() => {
    if (!visible) return;
    const target = document.getElementById(marker);
    target?.focus({ preventScroll: true });
    target?.scrollIntoView?.({ block: "center", inline: "nearest" });
  }, [visible, marker, requestedItem]);
  const canAct = (item: PlanItem, action: ItemAction) => {
    if (!canExec || projectReadOnly(project) || item.waived || item.envId !== env || item.projectId !== project.id) return false;
    switch (action) {
      case "skip":
        return projectAllows(project, action) && item.action !== "skip" &&
          ["pending", "failed", "cancelled", "canceled"].includes(item.executionStatus);
      case "waive":
        return projectAllows(project, action) && (item.executionStatus === "failed" || item.checkStatus === "failed");
      // 下线确认与核对状态是计划项命令，工程级 allowedActions 不枚举它们。
      case "confirm-removed":
        return manual(item) && (requestedItem !== item.id || !!selected);
      default:
        return item.executionStatus === "unconfirmed" || item.executionStatus === "manual_intervention";
    }
  };
  // 事件刷新可能改变权限、计划或处理状态，提交理由前复核当前行。
  const reasonModal = requested && items.some((item) => item.id === requested.item.id && canAct(item, requested.action))
    ? requested : null;

  const hexGroups = useMemo<HexGroup[]>(() => {
    const map = new Map<string, HexGroup>();
    for (const it of filtered) {
      const k = it.tier || "M2";
      const g = map.get(k) ?? { key: k, name: D.run.tier(k), items: [] };
      g.items.push({
        id: it.id, state: it.hexState,
        name: it.target ? msg.common.withNote(it.serviceName, it.target) : it.serviceName,
        why: [it.source, it.remark].filter(Boolean).join(msg.common.titleSep),
      });
      map.set(k, g);
    }
    return [...map.values()].sort((a, b) => tierOrder(a.key) - tierOrder(b.key));
  }, [filtered]);

  const runCounts = Object.fromEntries(progress.map((p) => [p.state, p.count]));
  const runLabels = {
    ok: D.run.legend.ok, run: D.run.legend.run, err: D.run.legend.fail, wait: D.run.legend.pending, skip: D.run.exec.skipped,
    ...Object.fromEntries(progress.map((p) => [p.state, p.label])),
  };
  const toggle = (state: string) => setHidden((prev) => prev.includes(state) ? prev.filter((x) => x !== state) : [...prev, state]);

  return (
    <VStack gap={16}>
      {requestedItem !== undefined && (
        <Notice type={selected || eligibility.isLoading ? "info" : "warning"}
          action={<Link to={envHref(env, "home")}>{D.run.backHome}</Link>}>
          {!canExec ? D.run.itemDenied : eligibility.error ? D.run.itemCheckError : eligibility.isLoading ? msg.common.loading :
            selected ? D.run.located(selected.serviceName, selected.targetKey) : D.run.itemGone}
          {eligibility.error && <Button size="small" onClick={() => void eligibility.refetch()}>{msg.common.retry}</Button>}
          <Button size="small" type="link" onClick={() => setParams((p) => { p.delete("item"); return p; }, { replace: true })}>
            {D.run.clearLocation}
          </Button>
        </Notice>
      )}
      {!manualOnly && !projectReadOnly(project) && tier !== "ALL" && D.run.intro[tier] && <Notice type="info">{D.run.intro[tier]}</Notice>}
      <PlanWarnings project={project} />
      <KeyValueStrip
        items={[
          checking ? { label: D.verify.passRate, value: verifyPassRate(project.summary) ?? msg.common.empty }
            : { label: D.run.facts.mode, value: manualOnly ? D.run.exec.pending_manual_confirm : tier === "M3" ? D.run.mode.parallel : D.run.mode.serial },
          { label: D.run.facts.digest, value: <CopyText value={project.planDigest} /> },
          { label: D.run.facts.items, value: filtered.length },
          { label: D.run.facts.attempts, value: filtered.reduce((a, i) => a + (i.attemptCount ?? 0), 0) },
        ]}
      />
      {!checking && progress.length > 0 && <SegmentBar parts={progress} legend={view === "table"} />}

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
        {checking ? checks.switcher : <Segmented
          size="small"
          value={view}
          onChange={(v) => setView(v as "table" | "hex")}
          options={[
            { value: "table", label: D.precheck.viewTable },
            { value: "hex", label: D.precheck.viewHex },
          ]}
        />}
      </HStack>

      {checking && checks.drawer}
      {checking && checks.grid ? checks.grid : !checking && view === "hex" ? (
        <VStack gap={12}>
          <HStack gap={4}>
            {!manualOnly && <HexLegend mode="run" counts={runCounts} hidden={hidden} labels={runLabels} onToggle={toggle} />}
            {/* 共享执行图例只有五态。额外状态使用独立的键和开关，格子按中性空心显示。 */}
            {progress.filter((p) => manualOnly || !hexStates("run").some(([key]) => p.state === key)).map((p) => (
              <Button key={p.state} className={s.planFilter} size="small" type="text" aria-pressed={!hidden.includes(p.state)} onClick={() => toggle(p.state)}>
                <StatusDot tone={p.tone} small>{p.label} <b>{p.count}</b></StatusDot>
              </Button>
            ))}
          </HStack>
          <HexGrid mode="run" groups={hexGroups} hidden={hidden} labels={runLabels} ariaLabel={D.run.allTiers} size={hexSizeFor(filtered.length)} unit={msg.common.defaultUnit} />
        </VStack>
      ) : (
        <DataTable<PlanRow>
          columns={[
            ...(checking ? planColumns.filter(c => c.key === "svc" || c.key === "tgt") : planColumns),
            { key: "seq", title: D.run.cols.seq, width: 68, dataIndex: "seq" },
            {
              key: "ck",
              title: D.run.cols.check,
              priority: checking ? 1 : 2,
              width: 112,
              render: (_, r) => checkResult(r),
            },
            { key: "dur", title: D.run.cols.duration, width: 96, render: (_, r) => <Duration seconds={r.durationMs ? Math.round(r.durationMs / 1000) : null} /> },
            planNote,
            {
              key: "ops",
              title: D.run.cols.actions,
              width: checking ? 146 : 164,
              render: (_, r) => (
                <RowActions max={checking ? 1 : 3}
                  actions={[
                    checking && { key: "check", label: D.verify.details, onClick: () => checks.open(r.id) },
                    r.executionId ? { key: "log", label: D.run.log, onClick: () => navigate(envHref(env, `ops/runs/${enc(r.executionId ?? "")}`)) } : false,
                    (r.attempts?.length ?? 0) > 0
                      ? { key: "attempts", label: D.detail.attemptsAction, onClick: () => setAttemptsItem(r) }
                      : false,
                    canAct(r, "reconcile")
                      ? { key: "reconcile", label: D.detail.actions.reconcile, onClick: () => setReasonModal({ action: "reconcile", item: r }) }
                      : false,
                    canAct(r, "confirm-succeeded")
                      ? { key: "confirmSucceeded", label: D.detail.actions["confirm-succeeded"], onClick: () => setReasonModal({ action: "confirm-succeeded", item: r }) }
                      : false,
                    canAct(r, "abandon-item")
                      ? { key: "abandonItem", label: D.detail.actions["abandon-item"], danger: true, onClick: () => setReasonModal({ action: "abandon-item", item: r }) }
                      : false,
                    canAct(r, "confirm-removed")
                      ? { key: "confirmRemoved", label: D.detail.actions["confirm-removed"], onClick: () => setReasonModal({ action: "confirm-removed", item: r }) }
                      : false,
                    canAct(r, "skip")
                      ? { key: "skip", label: D.detail.actions.skip, onClick: () => setReasonModal({ action: "skip", item: r }) }
                      : false,
                    canAct(r, "waive")
                      ? { key: "waive", label: D.detail.actions.waive, onClick: () => setReasonModal({ action: "waive", item: r }) }
                      : false,
                  ]}
                />
              ),
            },
          ]}
          {...(checking ? checks.table : { data: filtered })}
          rowKey={(r) => r.id}
          rowClassName={(r) => r.id === selected?.id ? s.locatedItem : ""}
          onRow={(r) => r.id === selected?.id ? { id: marker, tabIndex: -1, "aria-current": true } : {}}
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
        onSubmit={(text) => reasonModal && !act.isPending && act.mutate({ action: reasonModal.action, planItemId: reasonModal.item.id, text })}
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
            { key: "start", title: D.detail.attemptCols.startedAt, width: TIME_WIDTH, keepWidth: true, render: (_, a) => <Time value={a.startedAt} /> },
            { key: "end", title: D.detail.attemptCols.finishedAt, width: TIME_WIDTH, keepWidth: true, render: (_, a) => <Time value={a.finishedAt} /> },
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

const noChecks: PlanRow[] = [];
const checkLabels = {
  ok: D.precheck.status.passed, warn: D.precheck.status.warning,
  err: D.precheck.status.failed, idle: D.precheck.status.pending,
};

function checkState(row: PlanRow) {
  // 跳过、下线及豁免都不能凭内核的占位 passed 推断本次检查通过。
  if (row.action === "skip" || row.action === "remove" || row.waived) return "idle";
  switch (row.checkStatus) {
    case "passed": return "ok";
    case "warning": return "warn";
    case "failed": return "err";
    default: return "idle";
  }
}

function CheckDetail({ item, close }: { item?: PlanRow; close: () => void }) {
  const value = item?.checkDetails;
  const checks: unknown[] = value && typeof value === "object" && "checks" in value && Array.isArray(value.checks)
    ? value.checks : [];
  return (
    <FormDrawer title={D.verify.details} open={!!item} size={480} readOnly onSubmit={() => {}} onClose={close}>
      {item && <VStack>
        <Descriptions columns={1} items={[
          { label: D.run.cols.service, value: item.serviceName },
          { label: D.run.cols.target, value: <Mono>{item.target}</Mono> },
          { label: D.run.cols.check, value: checkResult(item) },
          { label: D.run.cols.remark, value: item.remark || msg.common.empty },
        ]} />
        {item.action !== "skip" && item.action !== "remove" && checks.map((c, index) => {
          if (!c || typeof c !== "object" || !("name" in c) || typeof c.name !== "string" ||
            !("passed" in c) || typeof c.passed !== "boolean") return null;
          const ms = "latencyMs" in c && typeof c.latencyMs === "number" && Number.isFinite(c.latencyMs) && c.latencyMs >= 0
            ? c.latencyMs : null;
          return <Descriptions key={index} columns={1} items={[
            { label: D.precheck.cols.category, value: c.name },
            { label: D.precheck.cols.status, value: c.passed ? checkLabels.ok : checkLabels.err },
            { label: D.run.cols.duration, value: ms === null ? msg.common.empty : `${ms} ms` },
          ]} />;
        })}
      </VStack>}
    </FormDrawer>
  );
}

// 调测场景使用 execute，其他交付场景使用 verify。只消费详情返回的本工程计划项。
function useCheckView(items: PlanRow[]) {
  const [params, setParams] = useSearchParams();
  const [marked, setMarked] = useState<Set<string>>(new Set());
  const [detail, open] = useState("");
  const [pager, setPager] = useState({ page: 1, pageSize: 20 });
  const page = Math.min(pager.page, Math.max(1, Math.ceil(items.length / pager.pageSize)));
  const visible = items.slice((page - 1) * pager.pageSize, page * pager.pageSize);
  const selected = useMemo(() => new Set(items.filter(it => marked.has(it.id)).map(it => it.id)), [items, marked]);
  const current = items.find(it => it.id === detail);
  const hex = items.length >= 20 && params.get("view") === "hex";
  const hidden = (params.get("hide") ?? "").split(",").filter(Boolean);
  function change(key: string, value: string) {
    const next = new URLSearchParams(params);
    if (key === "view" && !value && selected.size) {
      setPager({ ...pager, page: Math.floor(items.findIndex(it => selected.has(it.id)) / pager.pageSize) + 1 });
    }
    if (value) next.set(key, value);
    else next.delete(key);
    setParams(next, { replace: true });
  }

  const { groups, counts } = useMemo(() => {
    const map = new Map<string, HexGroup>();
    const counts: Record<string, number> = {};
    for (const row of items) {
      const state = checkState(row);
      const key = row.serviceName;
      const group = map.get(key) ?? { key, name: key, items: [] };
      counts[state] = (counts[state] ?? 0) + 1;
      const why = row.action === "skip" || row.action === "remove" ? row.actionLabel : D.run.check[row.checkStatus];
      group.items.push({ id: row.id, state, name: row.target || row.serviceName, why });
      map.set(key, group);
    }
    return { groups: [...map.values()], counts };
  }, [items]);

  const switcher = items.length >= 20 && (
    <Segmented size="small" value={hex ? "hex" : "table"}
      onChange={v => change("view", v === "hex" ? "hex" : "")}
      options={[{ value: "table", label: D.precheck.viewTable }, { value: "hex", label: D.precheck.viewHex }]} />
  );
  const table = {
    data: visible, total: items.length, page, pageSize: pager.pageSize,
    onPageChange: (page: number, pageSize: number) => setPager({ page, pageSize }),
    selection: {
      selected: [...selected], actions: [], onChange: (keys: React.Key[]) => setMarked(new Set(keys.map(String))),
    },
  };
  const grid = hex && <VStack gap={12}>
    <HStack justify="between">
      <HexLegend mode="check" counts={counts} labels={checkLabels} hidden={hidden}
        onToggle={st => change("hide", (hidden.includes(st) ? hidden.filter(x => x !== st) : [...hidden, st]).join(","))} />
      {!!selected.size && <Button size="small" onClick={() => setMarked(new Set())}>
        {msg.common.clearSelection} ({selected.size})
      </Button>}
    </HStack>
    <HexGrid mode="check" groups={groups} hidden={hidden} labels={checkLabels} selected={selected} onSelect={setMarked}
      onOpen={it => open(it.id)} ariaLabel={D.verify.details} size={hexSizeFor(items.length)} unit={msg.common.defaultUnit}
      hint={msg.common.hexHint} />
    <span className={s.muted}>{msg.common.total(String(items.length))}</span>
  </VStack>;
  return { grid, table, switcher, open, drawer: <CheckDetail item={current} close={() => open("")} /> };
}

function VerifyStep({ env, project, canExec }: { env: string; project: DeliveryProject; canExec: boolean }) {
  const verify = useProjectAction(env, project.id, () => executeProjectAction(env, project.id, "verify"), {
    success: D.detail.actionDone.verify,
  });

  const items = useMemo(() => planRows(project), [project]);
  const checks = useCheckView(items);
  const rate = verifyPassRate(project.summary) ?? msg.common.empty;

  return (
    <VStack gap={16}>
      <Notice
        type="info"
        action={
          <HStack>
            <Link to={envHref(env, "delivery/service-catalog")}>{D.run.configureChecks}</Link>
            {canExec && projectAllows(project, "verify") && (
              <Button size="small" type="primary" loading={verify.isPending} onClick={() => verify.mutate()}>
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

      <SectionTitle extra={checks.switcher}>{D.verify.details}</SectionTitle>
      {checks.drawer}
      {checks.grid || <DataTable<PlanRow>
        columns={[
          { key: "svc", title: D.run.cols.service, dataIndex: "serviceName" },
          { key: "tgt", title: D.run.cols.target, render: (_, r) => <Mono>{r.target}</Mono> },
          {
            key: "ck",
            title: D.run.cols.check,
            width: 130,
            render: (_, r) => checkResult(r),
          },
          { key: "err", title: D.run.cols.remark, ellipsis: true, render: (_, r) => r.remark || msg.common.empty },
          { key: "ops", title: D.run.cols.actions, width: 96, render: (_, r) =>
            <RowActions actions={[{ key: "detail", label: msg.common.detail, onClick: () => checks.open(r.id) }]} /> },
        ]}
        {...checks.table}
        rowKey={(r) => r.id}
        query={LOADED}
        empty={{ title: D.run.empty }}
      />}
    </VStack>
  );
}

// ───────────── 7. 验收报告与签收 ─────────────

function AcceptStep({ env, project, canExec }: { env: string; project: DeliveryProject; canExec: boolean }) {
  const confirm = useConfirm();
  const [signOpen, setSignOpen] = useState(false);
  const [signForm] = Form.useForm<{ signedBy: string; note?: string }>();
  const report = useAcceptanceReport(env, project.id, project.status === "accepted" || !!project.acceptanceReportId);

  const accept = useProjectAction(env, project.id, () => executeProjectAction(env, project.id, "accept"), {
    invalidate: [deliveryKeys.report(env, project.id), deliveryKeys.projects(env)],
    errorToast: false,
    success: D.detail.actionDone.accept,
  });
  const sign = useProjectAction(env, project.id, (v: { signedBy: string; note?: string }) => signoffAcceptanceReport(env, project.id, v), {
    invalidate: [deliveryKeys.report(env, project.id), deliveryKeys.envLedger(env)],
    success: D.accept.signed,
    onSuccess: () => setSignOpen(false),
  });

  const sum = project.summary;
  const canAccept = !!sum?.canAccept && canExec && projectAllows(project, "accept");
  // 报告签收是验收后独立的接口，只补充签收信息，不再更改已封存的工程。
  const canSign = canExec && project.status === "accepted" && !!report.data && !report.data.signedBy;

  return (
    <VStack gap={16}>
      <Notice type={sum?.canAccept || project.status === "accepted" ? "success" : "warning"}>
        {sum?.acceptBlocker && !projectReadOnly(project) ? D.accept.blocker(sum.acceptBlocker) : D.accept.intro}
      </Notice>

      {sum && (
        <div className={s.statStrip}>
          <div className={s.statCell}><span className={s.muted}>{D.accept.summary.total}</span><span className={s.statNum}>{sum.totalItems}</span></div>
          <div className={s.statCell}><span className={s.muted}>{D.accept.summary.succeeded}</span><span className={s.statNum}>{sum.succeededItems}</span></div>
          {!awaitingManualRemoval(project) && <div className={s.statCell}><span className={s.muted}>{D.accept.summary.failed}</span><span className={s.statNum}>{sum.failedItems}</span></div>}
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

      {report.error && <ErrorState error={report.error} onRetry={() => void report.refetch()} />}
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
                {canSign && (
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
              { label: D.accept.reportVersion, value: <Mono>{acceptanceVersion(report.data)}</Mono>, span: 2 },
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
              { key: "at", title: D.accept.waiverCols.at, width: TIME_WIDTH, keepWidth: true, render: (_, r) => <Time value={r.createdAt} /> },
            ]}
            data={project.waivers ?? []}
            rowKey={(r) => r.id}
            query={LOADED}
            empty={{ title: msg.common.empty }}
          />
        </>
      )}

      <FormModal
        open={signOpen && canSign}
        title={D.accept.signoff}
        submitText={D.accept.signoff}
        submitting={sign.isPending}
        onClose={() => setSignOpen(false)}
        onSubmit={() => signForm.submit()}
      >
        <Form form={signForm} layout="vertical" onFinish={(v) => { if (canSign) sign.mutate(v); }}>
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
