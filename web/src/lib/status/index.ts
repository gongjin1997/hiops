// 状态字典（DESIGN.md「状态与进度」）：所有状态归入五类，每类有固定的颜色和形状。
// 页面不得自己写状态颜色；字典里没有的值按中性显示原值，不报错、不留空，开发环境在控制台提示缺失。
import { msg } from '@/i18n'

export type Tone = 'neutral' | 'processing' | 'success' | 'warning' | 'error'

export interface StatusInfo {
  tone: Tone
  label: string
}

type Labels = typeof msg.status
export type StatusDomain = keyof Labels

const N: Tone = 'neutral'
const P: Tone = 'processing'
const S: Tone = 'success'
const W: Tone = 'warning'
const E: Tone = 'error'

/** 各对象状态值的类别。文案在 i18n/zh-CN/status.ts。 */
const tones: { [D in StatusDomain]: Record<keyof Labels[D], Tone> } = {
  project: {
    create: N,
    preparation: P,
    deploy: P,
    check: P,
    sucess: S,
    success: S,
    fail: E,
    draft: N,
    planned: N,
    approved: W,
    running: P,
    paused: W,
    stopped: W,
    verifying: P,
    verify_failed: E,
    pending_acceptance: W,
    accepted: S,
    failed: E,
    abandoned: N,
  },
  projectStep: { pending: N, active: P, done: S, blocked: W, skipped: N, failed: E, waived: N },
  projectService: {
    suspend: N,
    inplan: N,
    create: N,
    run: P,
    success: S,
    fail: E,
    cancel: N,
    skipped: N,
    skipped_dependency: N,
    dependency_failed: N,
  },
  projectItem: { waiting: P, dispatch: P, watch: P, held: W, success: S, fail: E, cancel: N },
  execution: {
    pending: N,
    queued: P,
    running: P,
    paused: W,
    succeeded: S,
    success: S,
    succeeded_with_warnings: W,
    failed: E,
    unconfirmed: W,
    manual_intervention: W,
    pending_manual_confirm: W,
    held: W,
    waived: S,
    skipped: N,
    dependency_failed: N,
    cancelled: N,
    canceled: N,
    cancelling: P,
    timeout: E,
    timed_out: E,
  },
  stack: {
    running: P,
    success: S,
    fail: E,
    timeout: E,
    stop: N,
    create: N,
    dispatching: P,
    unconfirmed: W,
    waiting: N,
  },
  sqlStep: { success: S, skipped: N, fail: E },
  opsJob: { running: P, success: S, fail: E, queued: P, canceled: N, cancelled: N },
  stackCommandJob: {
    queued: P,
    running: P,
    success: S,
    fail: E,
    canceled: N,
    timeout: W,
    unknown: N,
  },
  stackCheck: { missing: N, running: P, passed: S, failed: E, timeout: W, unknown: N },
  scriptNodeSync: { included: S, missing: E, stale: W, unknown: N },
  release: {
    queued: P,
    running: P,
    succeeded: S,
    failed: E,
    cancelled: N,
    cancelling: P,
    pending: N,
    waiting: W,
    skipped: N,
    uncertain: W,
  },
  change: {
    submitted: W,
    approved: W,
    paused: W,
    review: W,
    running: P,
    accepted: S,
    rejected: E,
    failed: E,
    cancelled: N,
    ready: W,
    pending: N,
    succeeded: S,
  },
  workflowRun: {
    pending: N,
    queued: P,
    running: P,
    waiting: W,
    cancelling: P,
    succeeded: S,
    failed: E,
    cancelled: N,
  },
  workflowStep: {
    pending: N,
    skipped: N,
    running: P,
    waiting: W,
    cancelling: P,
    succeeded: S,
    failed: E,
    cancelled: N,
  },
  schedule: { active: S, paused: W, completed: N, cancelled: N },
  scheduleOccurrence: { started: S, skipped: W, blocked: E, pending: N, failed: E },
  nodeJob: {
    queued: P,
    leased: P,
    succeeded: S,
    failed: E,
    unknown: W,
    expired: N,
    rolled_back: N,
  },
  nodeMaintenance: { queued: P, leased: P, succeeded: S, failed: E, rolled_back: W, expired: N },
  managedFile: { present: S, absent: N, unavailable: W },
  peerProbe: { queued: P, leased: P, reachable: S, unreachable: E, refused: W, expired: N },
  serviceUnit: {
    active: S,
    inactive: N,
    activating: P,
    deactivating: P,
    failed: E,
    reloading: P,
    maintenance: W,
  },
  schedulerFailure: { queued: P, running: P, done: S, failed: E, reconcile: W },
  enrollment: { issued: P, claimed: P, online: S, revoked: N, expired: N },
  agent: { registered: N, online: S, offline: E, disabled: N, maintenance: W, retired: N },
  saltMaster: {
    ok: S,
    online: S,
    running: S,
    active: S,
    success: S,
    configured: N,
    unknown: N,
    fail: E,
    failed: E,
    offline: E,
    stopped: N,
  },
  // 登记的进程在主机上的情况，来自 Go Agent 最近一次检查
  process: { running: S, missing: E, unknown: N },
  importRow: { create: S, update: P, same: N, error: E },
  hostLifecycle: { planned: P, active: S, maintenance: W, retired: N },
  inspectionOutcome: {
    ok: S,
    timeout: E,
    unregistered: W,
    rejected: E,
    disabled: N,
    denied: E,
    forbidden: E,
    duplicateReg: W,
    registered: N,
    pending: N,
    working: P,
    failed: E,
    missing: N,
    unchecked: N,
  },
  upgrade: {
    pending: W,
    waiting: W,
    queued: P,
    installing: P,
    running: P,
    succeeded: S,
    success: S,
    failed: E,
    fail: E,
  },
  resourceRequest: { requested: W, assigned: S, returned: N, withdrawn: N, rejected: E },
  account: { active: S, must_change: W, pending: W, locked: W, disabled: N },
  tokenHealth: { active: S, expiring: W, expired: E, revoked: N },
  integration: { configured_tested: S, configured_untested: W, test_failed: E, unconfigured: N },
  cert: { valid: S, ok: S, expiring: W, expiring_soon: W, expired: E },
  check: {
    passed: S,
    warning: W,
    failed: E,
    pending: W,
    unconfigured: W,
    unchecked: N,
    skipped: N,
    running: P,
    error: E,
    waived: S,
  },
  checkVerdict: {
    pass: S,
    passed: S,
    succeeded: S,
    fail: E,
    failed: E,
    error: E,
    timeout: E,
    pending: N,
    pending_config: W,
    running: P,
  },
  precheck: { passed: S, warning: W, failed: E, waived: S, pending: N },
  alert: { open: E, acknowledged: W, resolved: S, closed: N, silenced: N },
  auditOutcome: { success: S, failure: E, failed: E, denied: E },
  auditSign: { verified: S, unsigned: W, invalid: E },
  gatewayCall: { success: S, fail: E, error: E, denied: E, rate_limited: W },
  script: {
    draft: N,
    unconfirmed: W,
    pending_approval: W,
    approved: S,
    rejected: E,
    revoked: E,
    unregistered: W,
  },
  diffAction: { added: S, changed: W, removed: E, unchanged: N },
  manifestRevision: { active: S, pending: W, superseded: N, ignored: N },
  sourceVerification: { verified: S, inferred: W, reconciled: W },
  toggle: { enabled: S, disabled: N },
  online: { online: S, offline: E, unknown: N },
}

const warned = new Set<string>()

/** 开发环境提示字典缺值。同一张表的同一个值只提示一次，表格每行、每次渲染都会查表，不去重会刷屏。正式构建里这段会被去掉。 */
function warnMissing(scope: string, value: string): void {
  if (!import.meta.env.DEV) return
  const key = `${scope}\n${value}`
  if (warned.has(key)) return
  warned.add(key)
  // eslint-disable-next-line no-console
  console.warn(`[status] missing label in ${scope}: ${value}`)
}

/** 查状态：返回类别和显示文字。未知的值按中性显示原值，并在开发环境提示缺失。 */
export function statusOf<D extends StatusDomain>(
  domain: D,
  value: string | null | undefined,
): StatusInfo {
  const v = (value ?? '').trim()
  if (!v) return { tone: 'neutral', label: msg.common.empty }
  const labels = msg.status[domain] as Record<string, string>
  const toneMap = tones[domain] as Record<string, Tone>
  const key = Object.hasOwn(labels, v) ? v : v.toLowerCase()
  if (!Object.hasOwn(labels, key)) {
    warnMissing(`status.${domain}`, v)
    return { tone: 'neutral', label: v }
  }
  return { tone: toneMap[key] ?? 'neutral', label: labels[key]! }
}

/**
 * 查非状态类的业务枚举标签（动作、类型、来源、范围等，W08 / DESIGN.md「状态与进度」）。
 * 空值显示“—”；字典里没有的值原样返回并在开发环境控制台提示缺失。
 */
export function labelOf(
  labels: Readonly<Record<string, string>>,
  value: string | null | undefined,
  scope = 'label',
): string {
  const v = (value ?? '').trim()
  if (!v) return msg.common.empty
  if (Object.hasOwn(labels, v)) return labels[v]!
  const lower = v.toLowerCase()
  if (Object.hasOwn(labels, lower)) return labels[lower]!
  warnMissing(scope, v)
  return v
}

/** 按状态字典生成下拉筛选选项，确保筛选文案与表格状态一致。 */
export function statusOptions<D extends StatusDomain>(
  domain: D,
  keys?: readonly (keyof Labels[D] & string)[],
): { value: string; label: string }[] {
  const labels = msg.status[domain] as Record<string, string>
  const list = keys ?? (Object.keys(labels) as (keyof Labels[D] & string)[])
  return list.map((value) => ({ value, label: labels[value]! }))
}

/** 状态的语义色：只用来排序、归并计数；显示状态用 <Status>。 */
export const statusTone = (domain: StatusDomain, value: string | null | undefined): Tone =>
  statusOf(domain, value).tone

/** 是否为终态（用于停止轮询、断开事件流，DESIGN.md「刷新与实时数据」）。 */
export function isTerminal(domain: StatusDomain, value: string | null | undefined): boolean {
  const t = statusOf(domain, value).tone
  if (t === 'processing') return false
  const v = (value ?? '').toLowerCase()
  // 等待人工的状态不是终态：仍需刷新
  return ![
    'pending',
    'waiting',
    'held',
    'paused',
    'submitted',
    'approved',
    'review',
    'ready',
    'pending_acceptance',
    'unconfirmed',
    'manual_intervention',
    'pending_manual_confirm',
    'planned',
    'draft',
    'create',
    'issued',
    'claimed',
    'queued',
  ].includes(v)
}
