// 状态字典（DESIGN.md 5.17、8.2）：所有状态归入五类，每类有固定的颜色和形状。
// 页面不得自己写状态颜色；字典里没有的值按中性显示原值，不报错、不留空。
import { msg } from "@/i18n";

export type Tone = "neutral" | "processing" | "success" | "warning" | "error";

export interface StatusInfo {
  tone: Tone;
  label: string;
}

type Labels = typeof msg.status;
export type StatusDomain = keyof Labels;

const N: Tone = "neutral";
const P: Tone = "processing";
const S: Tone = "success";
const W: Tone = "warning";
const E: Tone = "error";

/** 各对象状态值的类别。文案在 i18n/zh-CN/status.ts。 */
const tones: { [D in StatusDomain]: Partial<Record<keyof Labels[D], Tone>> } = {
  project: {
    create: N, preparation: P, deploy: P, check: P, sucess: S, success: S, fail: E,
    draft: N, planned: N, approved: W, running: P, paused: W, pending_acceptance: W, accepted: S, failed: E, abandoned: N,
  },
  projectStep: { pending: N, active: P, done: S, blocked: W, skipped: N, failed: E, waived: N },
  projectService: {
    suspend: N, inplan: N, create: N, run: P, success: S, fail: E, cancel: N, skipped: N, skipped_dependency: N, dependency_failed: N,
  },
  projectItem: { waiting: P, dispatch: P, watch: P, held: W, success: S, fail: E, cancel: N },
  execution: {
    pending: N, queued: P, running: P, succeeded: S, succeeded_with_warnings: W, failed: E, unconfirmed: W,
    manual_intervention: W, skipped: N, cancelled: N, cancelling: P, timeout: E,
  },
  stack: { running: P, success: S, fail: E, timeout: E, stop: N, create: N, dispatching: P, unconfirmed: W, waiting: N },
  sqlStep: { success: S, skipped: N, fail: E },
  opsJob: { running: P, success: S, fail: E, queued: P, canceled: N, cancelled: N },
  release: { queued: P, running: P, succeeded: S, failed: E, cancelled: N, uncertain: W },
  change: {
    submitted: W, approved: W, paused: W, review: W, running: P, accepted: S, rejected: E, failed: E, cancelled: N,
    ready: W, pending: N, succeeded: S,
  },
  risk: { pending: W, approved: S, used: N, rejected: E, revoked: N, expired: N },
  approval: {
    pending: W, approved: S, used: N, rejected: E, revoked: N, expired: N, submitted: W, review: W, accepted: S,
    waiting: W, succeeded: S, failed: E, requested: W, assigned: S, returned: N, withdrawn: N, cancelled: N,
  },
  workflowRun: { running: P, cancelling: P, succeeded: S, failed: E, cancelled: N },
  workflowStep: { pending: N, skipped: N, running: P, waiting: W, succeeded: S, failed: E },
  nodeJob: { queued: P, leased: P, succeeded: S, failed: E, unknown: W, expired: N, rolled_back: N },
  enrollment: { issued: P, claimed: P, online: S, revoked: N, expired: N },
  agent: { registered: N, online: S, offline: E, disabled: N, maintenance: W },
  upgrade: { pending: W, queued: P, installing: P, running: P, succeeded: S, success: S, failed: E },
  resourceRequest: { requested: W, assigned: S, returned: N, withdrawn: N, rejected: E },
  account: { active: S, must_change: W, pending: W, locked: W, disabled: N },
  cert: { valid: S, expiring: W, expired: E },
  check: { passed: S, warning: W, failed: E, pending: W, unchecked: N, running: P, error: E },
  alert: { open: E, acknowledged: W, resolved: S, silenced: N },
  toggle: { enabled: S, disabled: N },
  online: { online: S, offline: E, unknown: N },
};

/** 查状态：返回类别和显示文字。未知的值按中性显示原值。 */
export function statusOf<D extends StatusDomain>(domain: D, value: string | null | undefined): StatusInfo {
  const v = (value ?? "").trim();
  if (!v) return { tone: "neutral", label: msg.common.empty };
  const labels = msg.status[domain] as Record<string, string>;
  const toneMap = tones[domain] as Record<string, Tone>;
  const key = v in labels ? v : v.toLowerCase();
  return { tone: toneMap[key] ?? "neutral", label: labels[key] ?? v };
}

/** 是否为终态（用于停止轮询、断开事件流，8.5 第 4 条）。 */
export function isTerminal(domain: StatusDomain, value: string | null | undefined): boolean {
  const t = statusOf(domain, value).tone;
  if (t === "processing") return false;
  const v = (value ?? "").toLowerCase();
  // 等待人工的状态不是终态：仍需刷新
  return !["pending", "waiting", "held", "paused", "submitted", "approved", "review", "ready", "pending_acceptance", "unconfirmed", "manual_intervention", "planned", "draft", "create", "issued", "claimed", "queued"].includes(v);
}
