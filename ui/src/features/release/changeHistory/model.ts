import type { ChangeBatch, ChangeDecision, ChangeDetail, ChangePlan, ReleaseEvent, ReleaseNodeTask, ReleaseRecord } from "../api";
import { belongs, unique, valid } from "../catalog/data";
import M from "./messages.json";

export function matches(plan: ChangePlan, filters: Record<string, string>, q: string) {
  const spec = plan.spec;
  const term = q.trim().toLowerCase();
  return (!filters.state || filters.state === plan.state) &&
    (!filters.application || filters.application === spec?.application) &&
    (!filters.environment || filters.environment === spec?.environment) &&
    (!term || [plan.id, spec?.name, spec?.application].some(value => value?.toLowerCase().includes(term)));
}
export function values(plans: ChangePlan[], field: "application" | "environment") {
  return [...new Set(plans.map(row => row.spec?.[field]).filter(Boolean))].sort().map(value => ({ value, label: value }));
}

type Scoped = { projectId?: string; environmentId?: string };
export function readPlans(value: ChangePlan[] | ({ items: ChangePlan[] } & Scoped), env: string) {
  const rows = Array.isArray(value) ? value : value?.items;
  if (!belongs(value as Scoped, env) || !Array.isArray(rows) || rows.some(p => !belongs(p as Scoped, env))) throw new Error(M.invalid);
  return unique(rows, row => row.id);
}

export function readArchive(value: ChangeDetail & Scoped, env: string, id: string) {
  if (!belongs(value, env) || !belongs(value.plan as Scoped, env) || value.plan.id !== id ||
    !Array.isArray(value.history ?? []) || !Array.isArray(value.batches ?? [])) throw new Error(M.invalid);
  const history = [...(value.history ?? [])].sort((a, b) => a.revision - b.revision);
  const batches = value.batches ?? [];
  if (history.some(h => !h || !Number.isSafeInteger(h.revision) || h.revision < 1 || !belongs(h as Scoped, env)) ||
    new Set(history.map(h => h.revision)).size !== history.length ||
    batches.some(b => !b || !Number.isSafeInteger(b.index) || b.index < 0 || !belongs(b as Scoped, env))) throw new Error(M.invalid);
  return { plan: value.plan, history, batches };
}

export type DecisionStage = "submit" | "approval" | "acceptance";
const actions: Record<DecisionStage, string[]> = { submit: ["submit"], approval: ["approve", "reject"], acceptance: ["accept"] };
export function decisions(history: ChangeDecision[], stage: DecisionStage) {
  return history.filter(h => actions[stage].includes(h.action));
}
export function title(action: string) {
  return Object.hasOwn(M.actions, action) ? M.actions[action as keyof typeof M.actions] : action;
}

export type Batch = { index: number; ids: string[]; link?: ChangeBatch; ambiguous: boolean };
export function plannedBatches(data: ChangeDetail): Batch[] {
  const groups = data.plan.spec?.batches ?? [];
  if (!Array.isArray(groups)) throw new Error(M.invalid);
  const links = new Map<number, ChangeBatch[]>();
  const seen = new Set<string>();
  const duplicated = new Set<string>();
  for (const link of data.batches) {
    links.set(link.index, [...(links.get(link.index) ?? []), link]);
    if (seen.has(link.releaseId)) duplicated.add(link.releaseId);
    seen.add(link.releaseId);
  }
  return groups.map((ids, index) => {
    const found = links.get(index) ?? [];
    const validPlan = Array.isArray(ids) && ids.length > 0 && ids.every(valid) && new Set(ids).size === ids.length;
    const ambiguous = found.length > 1 || (found.length === 1 &&
      (!validPlan || !valid(found[0].releaseId) || duplicated.has(found[0].releaseId)));
    return { index, ids: validPlan ? ids : [], link: ambiguous ? undefined : found[0], ambiguous };
  });
}

export type Result = { id: string; task?: ReleaseNodeTask; events: ReleaseEvent[] };
export function results(env: string, plan: ChangePlan, batch: Batch, row: ReleaseRecord): Result[] {
  const spec = plan.spec;
  if (!batch.link || !row || row.id !== batch.link.releaseId || row.projectId !== env || !belongs(row, env) ||
    !spec?.application || spec.application !== row.application || !spec.environment || spec.environment !== row.environment ||
    (spec.artifactId && spec.artifactId !== row.artifactId) || (spec.configVersionId && spec.configVersionId !== row.configVersionId) ||
    !Array.isArray(row.nodes ?? []) || !Array.isArray(row.events ?? [])) throw new Error(M.unavailable);
  const tasks = new Map<string, ReleaseNodeTask>();
  const ids = new Set<string>();
  const allowed = new Set(batch.ids);
  for (const task of row.nodes ?? []) {
    const scope = task as ReleaseNodeTask & Scoped & { releaseId?: string };
    if (!belongs(scope, env) || (scope.releaseId !== undefined && scope.releaseId !== row.id) ||
      !valid(task.id) || !allowed.has(task.nodeId) || tasks.has(task.nodeId) || ids.has(task.id)) throw new Error(M.unavailable);
    tasks.set(task.nodeId, task);
    ids.add(task.id);
  }
  return batch.ids.map(id => {
    const task = tasks.get(id);
    const events = task ? (row.events ?? []).filter(ev => ev?.taskId === task.id && ev.nodeId === id &&
      belongs(ev as Scoped, env) && ((ev as { releaseId?: string }).releaseId ?? row.id) === row.id) : [];
    return { id, task, events };
  });
}
