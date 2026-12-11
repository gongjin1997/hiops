// 统一状态字典（DESIGN.md 5.17 & 8.2；覆盖 P5-15 执行内核全部状态与各领域状态）。
// 业务页面不得硬编码状态色，一律查本字典。

const STATUS_MAP = {
  // 执行内核与通用运行状态
  queued: { label: "排队中", tone: "processing" },
  pending: { label: "待执行", tone: "warning" },
  preparing: { label: "准备中", tone: "processing" },
  running: { label: "执行中", tone: "processing" },
  dispatching: { label: "派发中", tone: "processing" },
  paused: { label: "已暂停", tone: "warning" },
  held: { label: "等待继续", tone: "warning" },
  unconfirmed: { label: "待核对", tone: "warning" },
  manual_intervention: { label: "需人工处理", tone: "error" },
  succeeded: { label: "成功", tone: "success" },
  success: { label: "成功", tone: "success" },
  sucess: { label: "成功", tone: "success" },
  succeeded_with_warnings: { label: "有告警的成功", tone: "warning" },
  failed: { label: "失败", tone: "error" },
  fail: { label: "失败", tone: "error" },
  timeout: { label: "超时", tone: "error" },
  skipped: { label: "已跳过", tone: "neutral" },
  cancelled: { label: "已取消", tone: "neutral" },
  canceled: { label: "已取消", tone: "neutral" },
  terminated: { label: "已终止", tone: "neutral" },

  // 交付工程、计划与验收
  draft: { label: "草稿", tone: "neutral" },
  planned: { label: "已规划", tone: "info" },
  approved: { label: "已批准", tone: "success" },
  accepted: { label: "已验收", tone: "success" },
  abandoned: { label: "已放弃", tone: "neutral" },
  waived: { label: "已豁免", tone: "warning" },
  passed: { label: "通过", tone: "success" },
  verified: { label: "已核验", tone: "success" },
  inferred: { label: "推断", tone: "warning" },
  reconciled: { label: "已确认", tone: "success" },
  drifted: { label: "存在漂移", tone: "error" },

  // 审批与变更
  pending_approval: { label: "待审批", tone: "warning" },
  awaiting_approval: { label: "待审批", tone: "warning" },
  awaiting_next_batch: { label: "等待下一批", tone: "warning" },
  awaiting_acceptance: { label: "待验收", tone: "warning" },
  rejected: { label: "已驳回", tone: "error" },
  revoked: { label: "已撤销", tone: "neutral" },
  consumed: { label: "已使用", tone: "neutral" },
  expired: { label: "已过期", tone: "neutral" },

  // 主机、节点与通道
  online: { label: "在线", tone: "success" },
  offline: { label: "离线", tone: "error" },
  active: { label: "使用中", tone: "success" },
  maintenance: { label: "维护中", tone: "warning" },
  retired: { label: "已退役", tone: "neutral" },
  disabled: { label: "已停用", tone: "neutral" },
  enabled: { label: "已启用", tone: "success" },
  issued: { label: "待接入", tone: "warning" },
  confirmed: { label: "已确认", tone: "success" },
  registered: { label: "未上报", tone: "warning" },
  unregistered: { label: "未接入", tone: "neutral" },

  // 告警、健康与集成状态
  open: { label: "未处理", tone: "error" },
  acknowledged: { label: "已接手", tone: "warning" },
  closed: { label: "已关闭", tone: "neutral" },
  resolved: { label: "已解决", tone: "success" },
  healthy: { label: "正常", tone: "success" },
  unhealthy: { label: "异常", tone: "error" },
  configured_ok: { label: "已配置并测试通过", tone: "success" },
  configured_tested: { label: "已配置并测试通过", tone: "success" },
  configured_untested: { label: "已配置未测试", tone: "warning" },
  test_failed: { label: "测试失败", tone: "error" },
  not_configured: { label: "未配置", tone: "neutral" },
  unconfigured: { label: "未配置", tone: "neutral" },
  not_started: { label: "未开始", tone: "neutral" },
  done: { label: "已完成", tone: "success" },
};

export function resolveStatus(raw) {
  if (raw === null || raw === undefined || raw === "") {
    return { label: "—", tone: "neutral", raw: "" };
  }
  const key = String(raw).trim().toLowerCase().replace(/[\s-]+/g, "_");
  if (STATUS_MAP[key]) {
    return { ...STATUS_MAP[key], raw: String(raw) };
  }
  return { label: String(raw), tone: "neutral", raw: String(raw) };
}

export function isTerminalStatus(raw) {
  const key = String(raw || "").trim().toLowerCase();
  return [
    "succeeded",
    "success",
    "sucess",
    "succeeded_with_warnings",
    "failed",
    "fail",
    "timeout",
    "skipped",
    "cancelled",
    "canceled",
    "terminated",
    "accepted",
    "abandoned",
    "rejected",
    "closed",
    "done",
  ].includes(key);
}

export const SCENARIO_META = {
  deploy: { label: "全量部署", desc: "基于齐套制品，按向导完成新站点的全量部署", stages: 4 },
  upgrade: { label: "补丁升级", desc: "对已有服务做日常维护和补丁升级，只动有变化的服务", stages: 4 },
  scaleOut: { label: "规格扩容", desc: "按现场规划调整实例数与资源规格，仅在新实例执行", stages: 4 },
  dialingTest: { label: "服务调测", desc: "快速执行全部已配置服务检查项，核验运行状态", stages: 3 },
  rollback: { label: "版本回滚", desc: "将服务实例回退到现网台账中记录的上一版本", stages: 4 },
};
