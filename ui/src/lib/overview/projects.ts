import { useQuery, useQueryClient } from "@tanstack/react-query";
import { authKeys, useMe, useNavigation, type Me, type Navigation } from "@/lib/auth";
import { envApi } from "@/lib/env";
import { api } from "@/lib/request/client";
import L from "./summary.json";

export const inProgress = (status: string) => status === "running" || status === "verifying";

export interface StageProgressInput {
  stageCount?: number;
  scenario?: string;
  status: string;
  currentStep?: string;
}

export interface StageProgress {
  total: number;
  done: number;
  failed: boolean;
  allOk: boolean;
}

/**
 * 依据交付场景阶段数、工程状态与当前步骤计算阶段条进度（与 workflow.EvaluateStepTree 对齐）：
 * - 4 阶段场景（deploy/upgrade/scaleOut/rollback）：scene_confirm(0) -> prepare/子步骤(1) -> execute/deploy_run/verify(2) -> accept(3)
 * - 3 阶段场景（dialingTest）：scene_confirm(0) -> execute/deploy_run/verify(1) -> accept(2)
 * - failed 与 verify_failed 均标失败；stopped、verify_failed、abandoned 保留所处阶段，不退回 0。
 */
export function projectStageProgress(p: StageProgressInput): StageProgress {
  const isThreeStage = p.scenario === "dialingTest" || p.stageCount === 3;
  const total = Math.max(1, p.stageCount || (isThreeStage ? 3 : 4));
  if (p.status === "accepted") return { total, done: total, failed: false, allOk: true };
  const failed = p.status === "failed" || p.status === "verify_failed";
  const execStage = Math.min(total - 1, isThreeStage ? 1 : 2);
  let done: number | undefined;
  switch (p.currentStep) {
    case "scene_confirm":
      done = 0;
      break;
    case "prepare":
    case "version_scripts":
    case "site_plan_params":
    case "precheck":
      done = Math.min(total - 1, 1);
      break;
    case "execute":
    case "deploy_run":
    case "verify":
      done = execStage;
      break;
    case "accept":
      done = Math.max(0, total - 1);
      break;
  }
  if (done === undefined) {
    switch (p.status) {
      case "pending_acceptance":
        done = Math.max(0, total - 1);
        break;
      case "running":
      case "verifying":
      case "stopped":
      case "failed":
      case "verify_failed":
        done = execStage;
        break;
      case "planned":
      case "approved":
        done = Math.min(total - 1, 1);
        break;
      default:
        done = 0;
    }
  }
  return { total, done, failed, allOk: false };
}

function updatedTimeParts(value?: string): { ms: number; tail: string } {
  if (typeof value !== "string" || !value.trim()) return { ms: -Infinity, tail: "" };
  const ms = Date.parse(value);
  if (!Number.isFinite(ms)) return { ms: -Infinity, tail: "" };
  // PostgreSQL 微秒在 Date.parse 中会被截断；毫秒相同时继续比较余下小数秒。
  const tail = (/\.(\d+)/.exec(value)?.[1] ?? "").padEnd(9, "0").slice(3, 9);
  return { ms, tail };
}

/**
 * 不改变共用缓存数组，按更新时间倒序截取最近工程；
 * 同一毫秒按小数秒倒序，完全相等时保留原接口顺序（created_at DESC, id DESC）。
 */
export function recentProjects<T extends { id: string; updatedAt?: string }>(rows: readonly T[], limit = 8): T[] {
  return rows
    .map((row, index) => ({ row, index, time: updatedTimeParts(row.updatedAt) }))
    .sort((a, b) => {
      if (a.time.ms !== b.time.ms) return b.time.ms - a.time.ms;
      const sub = b.time.tail.localeCompare(a.time.tail);
      if (sub !== 0) return sub;
      return a.index - b.index;
    })
    .slice(0, limit)
    .map((x) => x.row);
}

type Project = { id: string; envId: string; status: string };
type Page<T> = { items: T[]; nextCursor?: string };

export async function readProjects<T extends Project>(env: string, signal: AbortSignal, current: () => boolean) {
  const rows = new Map<string, T>();
  const seen = new Set<string>();
  let cursor: string | undefined;
  do {
    if (signal.aborted || !current()) throw new Error(L.invalid);
    const page: Page<T> = await api.get(envApi(env, "/delivery/projects"), {
      query: { limit: 200, cursor }, signal, expectedStatus: 200, get skipAuthRedirect() { return signal.aborted || !current(); },
    });
    if (signal.aborted || !current() || !Array.isArray(page?.items) || page.items.length > 200) throw new Error(L.invalid);
    for (const row of page.items) {
      if (row?.envId !== env || typeof row.id !== "string" || !row.id.trim() || rows.has(row.id) ||
        typeof row.status !== "string" || !row.status) throw new Error(L.invalid);
      rows.set(row.id, row);
    }
    cursor = page.nextCursor;
    if (cursor !== undefined) {
      if (typeof cursor !== "string" || !cursor.trim() || !page.items.length || seen.has(cursor)) throw new Error(L.invalid);
      seen.add(cursor);
    }
  } while (cursor);
  return Array.from(rows.values());
}

function scope(env: string, me?: Me, nav?: Navigation) {
  return me?.user?.id && nav?.environmentId === env && nav.permissions.includes("delivery.project:read") &&
    JSON.stringify([me.user.id, me.user.subjectType, nav.permissions.includes("delivery.project:write")]);
}

// 与工程列表共用同一批数据。近期卡片只在完整读取之后截取展示行。
export function useProjectIndex<T extends Project>(env: string, base: readonly string[]) {
  const client = useQueryClient();
  const me = useMe();
  const nav = useNavigation(env);
  const key = !me.error && !nav.error && !nav.isFetching && scope(env, me.data, nav.data);
  const current = () => {
    const actor = client.getQueryState<Me>(authKeys.me);
    const access = client.getQueryState<Navigation>(authKeys.navigation(env));
    return !!key && actor?.status === "success" && access?.status === "success" && access.fetchStatus === "idle" &&
      scope(env, actor.data, access.data) === key;
  };
  return useQuery({
    queryKey: [...base, key], enabled: !!key, gcTime: 0, staleTime: 0, retry: false,
    queryFn: ({ signal }) => readProjects<T>(env, signal, current),
    refetchInterval: q => !q.state.error && q.state.data?.some(p => inProgress(p.status)) ? 15_000 : false,
  });
}
