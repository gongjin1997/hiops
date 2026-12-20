// 交付管理纯辅助函数：状态色板、步骤树转换与导航、层级排序、规格数值单位解析、规则变量校验（零 UI 依赖）。
import type { StepState, StepTreeItem } from "@/components/StepTree/StepTree";
import { msg } from "@/i18n";
import { labelOf, statusOf, type Tone } from "@/lib/status";
import type { AcceptanceReport, ArtifactRuleVariable, DeliveryProject, PlanItem } from "./api";

export interface RawStepNode {
  key: string;
  label: string;
  stage: string;
  description: string;
  dataSource: string;
  actionHint: string;
  status: string;
  gateSatisfied: boolean;
  gateReason?: string;
  children?: RawStepNode[];
}

export function mapStepState(status: string): StepState {
  switch (status) {
    case "done":
      return "done";
    case "skipped":
      return "available";
    case "active":
      return "running";
    case "failed":
      return "failed";
    case "blocked":
      return "todo";
    default:
      return "todo";
  }
}

/** 把后端返回的嵌套步骤树展平为 StepTree 渲染项（保持 1/2/3 级结构）。 */
export function flattenStepTree(nodes: RawStepNode[], toFor: (key: string) => string): StepTreeItem[] {
  const out: StepTreeItem[] = [];
  const walk = (list: RawStepNode[], level: 1 | 2 | 3) => {
    for (const n of list) {
      const children = n.children ?? [];
      let meta: string | undefined;
      if (children.length > 0) {
        const done = children.filter((c) => c.status === "done" || c.status === "skipped").length;
        meta = `${done} / ${children.length}`;
      }
      if (n.status === "skipped") meta = msg.delivery.run.exec.skipped;
      const state = mapStepState(n.status);
      out.push({
        key: n.key,
        label: n.label,
        level,
        state,
        meta,
        to: toFor(n.key),
        reason: n.gateReason || undefined,
      });
      if (children.length > 0) {
        walk(children, level === 1 ? 2 : 3);
      }
    }
  };
  walk(nodes, 1);
  return out;
}

/** 收集步骤树中所有可点击的叶子步骤键（无子项时取自身）。 */
export function leafStepKeys(nodes: RawStepNode[]): string[] {
  const out: string[] = [];
  const walk = (list: RawStepNode[]) => {
    for (const n of list) {
      if (n.children && n.children.length > 0) walk(n.children);
      else out.push(n.key);
    }
  };
  walk(nodes);
  return out;
}

export function findStepNode(nodes: RawStepNode[], key: string): RawStepNode | undefined {
  for (const n of nodes) {
    if (n.key === key) return n;
    if (n.children?.length) {
      const hit = findStepNode(n.children, key);
      if (hit) return hit;
    }
  }
  return undefined;
}

export function neighborSteps(nodes: RawStepNode[], activeKey: string): { prev?: string; next?: string } {
  const leaves = leafStepKeys(nodes);
  const idx = leaves.indexOf(activeKey);
  if (idx < 0) return {};
  return {
    prev: idx > 0 ? leaves[idx - 1] : undefined,
    next: idx + 1 < leaves.length ? leaves[idx + 1] : undefined,
  };
}

/** 计算工程列表阶段条的完成段数、失败状态与标签。 */
export function projectStageProgress(
  stageCount: number,
  status: string,
  currentStep: string,
  stepTree?: RawStepNode[],
): { total: number; done: number; failed: boolean; allOk: boolean } {
  const total = Math.max(1, stageCount || stepTree?.length || 4);
  if (status === "accepted") return { total, done: total, failed: false, allOk: true };
  if (stepTree && stepTree.length > 0) {
    const done = stepTree.filter((n) => n.status === "done" || n.status === "skipped").length;
    const failed = status === "failed" || stepTree.some((n) => n.status === "failed");
    return { total: stepTree.length, done, failed, allOk: false };
  }
  const map: Record<string, number> = {
    scene_confirm: 0,
    prepare: 1,
    version_scripts: 1,
    site_plan_params: 1,
    precheck: 1,
    execute: 2,
    deploy_run: 2,
    verify: 2,
    accept: Math.max(0, total - 1),
  };
  const done = Math.min(total - 1, map[currentStep] ?? 0);
  return { total, done, failed: status === "failed", allOk: false };
}

/**
 * 列表里的当前阶段名（7.3“阶段条加当前阶段”）：currentStep 是一级阶段或它的子步骤，取所在一级阶段的名称；
 * 已验收的工程停在最后一个阶段。场景定义还没取到时返回 undefined，阶段条退回写“2/4”。
 */
export function projectStageLabel(
  steps: { key: string; label: string; children?: { key: string }[] }[] | undefined,
  currentStep: string,
  status: string,
): string | undefined {
  if (!steps?.length) return undefined;
  if (status === "accepted") return steps[steps.length - 1].label;
  return steps.find((st) => st.key === currentStep || st.children?.some((c) => c.key === currentStep))?.label ?? steps[0].label;
}

export function tierOrder(tier?: string): number {
  const t = (tier ?? "").toUpperCase();
  if (t === "M1") return 1;
  if (t === "M2") return 2;
  if (t === "M3") return 3;
  return 9;
}

/** 解析 CPU / 内存规格值（如 500m、2、4Gi、512Mi），供结构化数值+单位表单使用（D26）。 */
export function specParts(raw: string | undefined, defaultUnit: string) {
  const s = (raw ?? "").trim();
  if (!s) return { amount: null, unit: defaultUnit };
  const m = /^(\d+(?:\.\d+)?)\s*([A-Za-z]*)$/.exec(s);
  if (!m) return { amount: null, unit: defaultUnit };
  // m 是新申请的输入默认值。已有的无后缀 CPU 数值按核读取。
  return { amount: m[1], unit: m[2] || (defaultUnit === "m" ? "core" : defaultUnit) };
}

export function parseSpecQuantity(raw: string | undefined, defaultUnit: string) {
  const { amount, unit } = specParts(raw, defaultUnit);
  return { amount: amount == null ? null : Number(amount), unit };
}

export function formatSpecQuantity(amount: number | string | null | undefined, unit: string): string {
  if (amount == null || amount === "") return "";
  if (typeof amount === "number" && (!Number.isFinite(amount) || amount <= 0)) return "";
  return unit === "core" ? String(amount) : `${amount}${unit}`;
}

/** 提取路径规则里的占位变量（兼容 {var}、${var}、{{var}}），校验是否存在未声明变量。 */
export function extractRulePlaceholders(pattern: string): string[] {
  const found = new Set<string>();
  const re = /\$\{([A-Za-z0-9_.-]+)\}|\{\{\s*([A-Za-z0-9_.-]+)\s*\}\}|\{([A-Za-z0-9_.-]+)\}/g;
  let m: RegExpExecArray | null;
  while ((m = re.exec(pattern)) !== null) {
    const name = m[1] || m[2] || m[3];
    if (name) found.add(name);
  }
  return [...found];
}

export function unresolvedRuleVariables(storageRule: string, registryRule: string, declared: string[]): string[] {
  const known = new Set(declared.map((x) => x.trim()).filter(Boolean));
  const used = new Set([...extractRulePlaceholders(storageRule), ...extractRulePlaceholders(registryRule)]);
  return [...used].filter((v) => !known.has(v));
}

export interface ArtifactRuleVariableDraft {
  varname: string;
  mapfield: string;
  splitrule: string;
  scope?: string;
  extra?: Record<string, unknown>;
}

/** 对齐后端 wire.RuleVariable 与 path_rules.go ruleVariables 的字段口径。 */
export const RULE_VARIABLE_RE = /^[A-Za-z0-9._-]{1,64}$/;
export const RULE_SPLITRULE_MAX_RUNES = 128;
export const RULE_VARIABLES_MAX = 200;

function unwrapRuleVariableList(raw: unknown): unknown[] {
  if (Array.isArray(raw)) return raw;
  if (typeof raw === "string" && raw.trim().startsWith("[")) {
    try {
      const parsed: unknown = JSON.parse(raw);
      return Array.isArray(parsed) ? parsed : [];
    } catch {
      return [];
    }
  }
  return [];
}

export function parseVariableNames(raw: unknown): string[] {
  const list = unwrapRuleVariableList(raw);
  const out: string[] = [];
  for (const item of list) {
    if (typeof item === "string" && item.trim()) out.push(item.trim());
    else if (item && typeof item === "object" && !Array.isArray(item)) {
      const rec = item as Record<string, unknown>;
      const k = rec.varname ?? rec.name ?? rec.key ?? rec.variable;
      if (typeof k === "string" && k.trim()) out.push(k.trim());
    }
  }
  return [...new Set(out)];
}

/** 将后端返回的 variables 列表转为结构化表单项，保留既有 scope 与其他扩展字段不丢失。 */
export function parseArtifactRuleVariables(raw: unknown): ArtifactRuleVariableDraft[] {
  const list = unwrapRuleVariableList(raw);
  const out: ArtifactRuleVariableDraft[] = [];
  for (const item of list) {
    if (typeof item === "string" && item.trim()) {
      out.push({ varname: item.trim(), mapfield: "", splitrule: "" });
      continue;
    }
    if (!item || typeof item !== "object" || Array.isArray(item)) continue;
    const rec = item as Record<string, unknown>;
    const varname =
      typeof rec.varname === "string"
        ? rec.varname
        : typeof rec.name === "string"
          ? rec.name
          : typeof rec.key === "string"
            ? rec.key
            : typeof rec.variable === "string"
              ? rec.variable
              : "";
    const mapfield = typeof rec.mapfield === "string" ? rec.mapfield : "";
    const splitrule = typeof rec.splitrule === "string" ? rec.splitrule : "";
    const scope = typeof rec.scope === "string" && rec.scope.trim() ? rec.scope.trim() : undefined;
    const extra: Record<string, unknown> = {};
    for (const [k, v] of Object.entries(rec)) {
      if (k !== "varname" && k !== "mapfield" && k !== "splitrule" && k !== "scope") {
        extra[k] = v;
      }
    }
    out.push({
      varname,
      mapfield,
      splitrule,
      ...(scope ? { scope } : {}),
      ...(Object.keys(extra).length > 0 ? { extra } : {}),
    });
  }
  return out;
}

/** 将结构化变量行序列化为后端 ruleVariables 可接受的对象数组，无损保留既有字段与空数组。 */
export function serializeArtifactRuleVariables(rows: ArtifactRuleVariableDraft[] | undefined): ArtifactRuleVariable[] {
  if (!Array.isArray(rows) || rows.length === 0) return [];
  return rows.map((row) => {
    const out: ArtifactRuleVariable = {
      ...(row.extra ?? {}),
      varname: (row.varname ?? "").trim(),
      mapfield: (row.mapfield ?? "").trim(),
    };
    // splitrule 中的空格可能是有效分隔符（如 "/ :,1"），非空时原样保留，清空后移除字段。
    if (row.splitrule) out.splitrule = row.splitrule;
    else delete out.splitrule;
    const scope = (row.scope ?? "").trim();
    if (scope) out.scope = scope;
    else delete out.scope;
    return out;
  });
}

/** 按后端 ruleVariables 的逐项顺序定位首个非法变量子字段，用于将 422 variables 精确标红并聚焦。 */
export function findInvalidRuleVariableField(rows: ArtifactRuleVariableDraft[] | undefined): (string | number)[] | null {
  if (!Array.isArray(rows) || rows.length === 0 || rows.length > RULE_VARIABLES_MAX) return null;
  for (let i = 0; i < rows.length; i += 1) {
    const row = rows[i];
    if (!RULE_VARIABLE_RE.test((row?.varname ?? "").trim())) return ["variables", i, "varname"];
    if (!RULE_VARIABLE_RE.test((row?.mapfield ?? "").trim())) return ["variables", i, "mapfield"];
    if (Array.from(row?.splitrule ?? "").length > RULE_SPLITRULE_MAX_RUNES) return ["variables", i, "splitrule"];
  }
  return null;
}

export function projectReadOnly(project: DeliveryProject): boolean {
  return project.readOnly || project.status === "accepted" || project.status === "abandoned";
}

export function projectAllows(project: DeliveryProject, action: string): boolean {
  return !projectReadOnly(project) && !!project.allowedActions?.includes(action);
}

/** 验收后只读封存值。历史报告可能没有快照或没有记录版本。 */
export function acceptanceVersion(report: AcceptanceReport): string {
  return report.version?.trim() || report.snapshot?.version?.trim() ||
    report.snapshot?.rollbackVersions?.map((v) => v.version?.trim()).filter(Boolean).join(msg.common.listSep) ||
    msg.common.empty;
}

function scopedItems(project: DeliveryProject) {
  return (project.planItems ?? []).filter((it) => it.envId === project.envId && it.projectId === project.id);
}

function unfinished(item: PlanItem): boolean {
  return !item.waived && item.action !== "skip" && item.action !== "check" &&
    !["succeeded", "succeeded_with_warnings", "success", "skipped", "waived"].includes(item.executionStatus);
}

export function awaitingManualRemoval(project: DeliveryProject): boolean {
  if (project.summary?.failedItems || project.summary?.checksFailed) return false;
  const remaining = scopedItems(project).filter(unfinished);
  return remaining.length > 0 && remaining.every((it) => it.action === "remove" && it.executionStatus === "pending_manual_confirm");
}

export interface RetryPlanSummary {
  complete: boolean;
  total: number;
  failed: number;
  cancelled: number;
  pending: number;
  unconfirmed: number;
  hasUnconfirmed: boolean;
}

/**
 * 对照后端 RetryFailed 与 checkUnconfirmedItems 统计本次重试覆盖的计划项范围：
 * 排除 skip、check 与 waived，按 failed、cancelled、pending 计数；
 * 计划项缺失、含错属项或与 summary.totalItems 不一致时标记 complete=false，不编造数量。
 */
export function retryPlanSummary(project: DeliveryProject): RetryPlanSummary {
  const rawItems = project.planItems;
  const scoped = scopedItems(project);
  const summary = project.summary;
  const complete =
    Array.isArray(rawItems) &&
    scoped.length === rawItems.length &&
    (summary !== undefined
      ? scoped.length === summary.totalItems &&
        scoped.length >= summary.executableItems &&
        scoped.length >= summary.failedItems + summary.unconfirmedItems
      : scoped.length > 0);

  let failed = 0;
  let cancelled = 0;
  let pending = 0;
  let unconfirmed = 0;

  for (const it of scoped) {
    if (it.action === "skip" || it.action === "check" || it.waived) continue;
    if (it.executionStatus === "unconfirmed" || it.executionStatus === "manual_intervention") {
      unconfirmed++;
    } else if (it.executionStatus === "failed") {
      failed++;
    } else if (it.executionStatus === "cancelled") {
      cancelled++;
    } else if (it.executionStatus === "pending") {
      pending++;
    }
  }

  const summaryUnconfirmed = summary?.unconfirmedItems ?? 0;
  return {
    complete,
    total: failed + cancelled + pending,
    failed,
    cancelled,
    pending,
    unconfirmed,
    hasUnconfirmed: unconfirmed > 0 || summaryUnconfirmed > 0,
  };
}

/** 生成重试弹窗与生产二次确认共用的提示文案（与 RetryFailed 统计口径一致）。 */
export function retryConfirmMessage(project: DeliveryProject): string {
  const DT = msg.delivery.detail;
  const info = retryPlanSummary(project);
  if (info.hasUnconfirmed) {
    const exactUnconfirmed =
      info.complete && info.unconfirmed > 0 && (project.summary === undefined || info.unconfirmed === project.summary.unconfirmedItems)
        ? info.unconfirmed
        : undefined;
    return DT.retryBlockedUnconfirmed(exactUnconfirmed);
  }
  if (!info.complete) return DT.retryIncomplete;
  if (info.total === 0) return DT.retryEmpty;
  const parts: string[] = [];
  if (info.failed > 0) parts.push(DT.retryParts.failed(info.failed));
  if (info.cancelled > 0) parts.push(DT.retryParts.cancelled(info.cancelled));
  if (info.pending > 0) parts.push(DT.retryParts.pending(info.pending));
  return DT.retryBody(info.total, parts.join(msg.common.listSep));
}

export interface PrecheckTarget {
  versionId: string;
  version: string;
}

/** 仅回滚计划逐项决定目标。缩容项的 toVersionId 是卸载脚本来源，不能替代工程目标。 */
export function projectPrechecks(project: DeliveryProject) {
  const targets = new Map<string, PrecheckTarget>();
  const missing: PlanItem[] = [];
  const explicit = project.targetVersionId?.trim();
  if (project.scenario === "rollback") {
    const planned = scopedItems(project).filter((it) => it.action === "rollback" && unfinished(it));
    for (const item of planned.sort((a, b) => a.seq - b.seq)) {
      const versionId = item.toVersionId?.trim();
      if (!versionId || (explicit && versionId !== explicit)) {
        missing.push(item);
      } else if (!targets.has(versionId)) {
        targets.set(versionId, { versionId, version: item.toVersion?.trim() || (explicit ? project.targetVersion : "") });
      }
    }
  }
  if (explicit && (project.scenario !== "rollback" || !project.planItems?.length)) {
    targets.set(explicit, { versionId: explicit, version: project.targetVersion });
  }
  return { targets: [...targets.values()], missing };
}

/** 判定预检失败项是否允许豁免（B15、D-05）：证书、数据库连通、端口和节点在线四类可豁免。 */
export function isPrecheckWaivable(item: { category?: string; details?: unknown }): boolean {
  const cat = (item.category ?? "").trim();
  if (cat !== "certificate_expiry" && cat !== "connectivity_db" && cat !== "port_check" && cat !== "node_online") {
    return false;
  }
  if (item.details && typeof item.details === "object") {
    const rec = item.details as Record<string, unknown>;
    if (rec.waivable === false) return false;
  }
  return true;
}

/** 人工下线的确认理由记在 waiveReason。旧计划的 reason 在确认后可能仍要求点击确认。 */
export function planItemRemark(item: Partial<PlanItem>): string {
  if (item.action === "remove" && !item.scriptName && ["succeeded", "success", "succeeded_with_warnings"].includes(item.executionStatus ?? "")) {
    return item.waiveReason?.trim() || item.lastError?.trim() || "";
  }
  if (item.action === "skip" && item.reason?.trim()) return item.reason.trim();
  return item.lastError?.trim() || item.reason?.trim() || item.waiveReason?.trim() || "";
}

const run = msg.delivery.run;
const executionHexStates: Record<string, string> = {
  succeeded: "ok", success: "ok", running: "run", failed: "err", pending: "wait", skipped: "skip", canceled: "cancelled",
};

/** 计划预览、执行表和蜂窝共用逐项状态。普通不变与无法自动回退在接口里都是 skip/skipped。 */
export function planRows(project: DeliveryProject) {
  const databases = new Set(project.skippedRollbackDatabases);
  const notices = new Set(project.warnings);
  return scopedItems(project).map((item) => {
    const skippedDB = item.action === "skip" && item.targetKind === "database" &&
      (databases.has(item.serviceName) || item.reason?.includes(run.noAutoRollback));
    const missingService = item.action === "skip" && item.targetKind === "external" &&
      (item.targetKey === `service:${item.serviceName}` || notices.has(item.reason ?? ""));
    let status = item.executionStatus;
    if (item.action === "skip") status = skippedDB || missingService ? "skipped" : "unchanged";
    const label = status === "unchanged" ? run.action.skip : run.exec[status] ?? statusOf("execution", status).label;
    const actionLabel = item.action === "skip" && status === "skipped" ? msg.delivery.detail.actions.skip : labelOf(run.action, item.action, "delivery.action");
    const remark = planItemRemark(item);
    const source = item.action === "remove"
      ? run.removeSource(item.fromVersion || msg.common.empty, item.scriptName, status === "pending" || status === "pending_manual_confirm")
      : "";
    const target = missingService ? undefined : item.targetKey;
    const targetVersion = item.action === "remove" || missingService ? undefined : item.toVersion;
    const hexState = executionHexStates[status] ?? status;
    return { ...item, actionLabel, target, targetVersion, status, label, tone: status === "unchanged" ? "neutral" as const : statusOf("execution", status).tone, hexState, source, remark };
  });
}

export type PlanRow = ReturnType<typeof planRows>[number];

/** 取消、待人工确认、待核对等状态均按当前层级的计划项分别计数。 */
export function planProgress(rows: PlanRow[]) {
  const counts = new Map<string, { state: string; label: string; tone: Tone; count: number }>();
  for (const { hexState: state, label, tone } of rows) {
    const part = counts.get(state);
    if (part) part.count++;
    else counts.set(state, { state, label, tone, count: 1 });
  }
  return [...counts.values()];
}

/** 从后端 summary 直接计算调测通过率（仅计入有检查项的项，避免将未配置或无需部署项计入分母）。 */
export function verifyPassRate(
  summary?: { checksPassed: number; checksFailed: number; checksPending: number; checksUnconfigured: number },
): string | null {
  if (!summary) return null;
  const totalChecked = summary.checksPassed + summary.checksFailed + summary.checksPending;
  if (totalChecked <= 0) return null;
  return `${Math.round((summary.checksPassed / totalChecked) * 100)}%`;
}

/** 计算跳过某服务后直接与间接依赖它的全部下游服务名称（B21，按计划项顺序去重）。 */
export function findDownstreamServices(
  items: { serviceName: string; dependsOn?: string[] }[],
  serviceName: string,
): string[] {
  const skipped = new Set<string>([serviceName]);
  let changed = true;
  while (changed) {
    changed = false;
    for (const it of items) {
      if (skipped.has(it.serviceName)) continue;
      if ((it.dependsOn ?? []).some((dep) => skipped.has(dep))) {
        skipped.add(it.serviceName);
        changed = true;
      }
    }
  }
  skipped.delete(serviceName);
  const out: string[] = [];
  const seen = new Set<string>();
  for (const it of items) {
    if (skipped.has(it.serviceName) && !seen.has(it.serviceName)) {
      seen.add(it.serviceName);
      out.push(it.serviceName);
    }
  }
  return out;
}
