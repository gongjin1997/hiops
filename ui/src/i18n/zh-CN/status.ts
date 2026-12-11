// 状态文案（DESIGN.md 8.2）。页面显示的文字以这里为准，不另起名字；类别（颜色与形状）在 lib/status。
// 同一个业务状态在所有页面用同一个词；库里的拼写差异在这里归并（工程成功在库里是 sucess）。
export const status = {
  /** 交付工程：原接口（第 1 轨）与新接口（第 2 轨）两套取值 */
  project: {
    create: "未开始", preparation: "准备中", deploy: "部署中", check: "调测中", sucess: "成功", success: "成功", fail: "失败",
    draft: "未开始", planned: "已计划", approved: "已批准", running: "执行中", paused: "已暂停",
    pending_acceptance: "待验收", accepted: "已验收", failed: "失败", abandoned: "已放弃",
  },
  /** 工程的步骤（后端判定） */
  projectStep: { pending: "未开始", active: "进行中", done: "已完成", blocked: "未满足条件", skipped: "已跳过", failed: "失败", waived: "已豁免" },
  /** 工程里的服务与计划项 */
  projectService: {
    suspend: "未开始", inplan: "已计划", create: "已创建", run: "执行中", success: "成功", fail: "失败", cancel: "已取消",
    skipped: "已跳过", skipped_dependency: "因依赖失败跳过", dependency_failed: "因依赖失败跳过",
  },
  /** 工程的执行项 */
  projectItem: { waiting: "等待", dispatch: "派发中", watch: "执行中", held: "等待继续", success: "成功", fail: "失败", cancel: "已取消" },
  /** 执行内核的统一状态（模板部署、交付第 2 轨、运维作业） */
  execution: {
    pending: "待执行", queued: "排队中", running: "执行中", succeeded: "成功", succeeded_with_warnings: "有告警的成功",
    failed: "失败", unconfirmed: "待核对", manual_intervention: "需人工处理", skipped: "已跳过", cancelled: "已取消",
    cancelling: "终止中", timeout: "超时",
  },
  /** 部署堆栈与步骤 */
  stack: {
    running: "执行中", success: "成功", fail: "失败", timeout: "超时", stop: "已终止", create: "已创建", dispatching: "派发中",
    unconfirmed: "结果待确认", waiting: "等待",
  },
  /** 数据库脚本步骤 */
  sqlStep: { success: "执行成功", skipped: "版本已执行，已跳过", fail: "失败" },
  /** 基础运维作业与目标主机 */
  opsJob: { running: "执行中", success: "成功", fail: "失败", queued: "排队中", canceled: "已取消", cancelled: "已取消" },
  /** 发布与节点任务 */
  release: { queued: "排队中", running: "执行中", succeeded: "成功", failed: "失败", cancelled: "已取消", uncertain: "结果待确认" },
  /** 变更与批次 */
  change: {
    submitted: "待审批", approved: "已批准", paused: "等待下一批", review: "待验收", running: "执行中", accepted: "已验收",
    rejected: "已驳回", failed: "失败", cancelled: "已取消", ready: "待执行", pending: "未开始", succeeded: "成功",
  },
  /** 高危操作审批 */
  risk: { pending: "待审批", approved: "已批准", used: "已使用", rejected: "已驳回", revoked: "已撤销", expired: "已过期" },
  /** 审批中心的统一状态 */
  approval: {
    pending: "待审批", approved: "已批准", used: "已使用", rejected: "已驳回", revoked: "已撤销", expired: "已过期",
    submitted: "待审批", review: "待验收", accepted: "已验收", waiting: "待通过", succeeded: "已通过", failed: "已拒绝",
    requested: "待审批", assigned: "已分配", returned: "已归还", withdrawn: "已撤回", cancelled: "已取消",
  },
  /** 编排运行与步骤 */
  workflowRun: { running: "执行中", cancelling: "终止中", succeeded: "成功", failed: "失败", cancelled: "已取消" },
  workflowStep: { pending: "未开始", skipped: "已跳过", running: "执行中", waiting: "待通过", succeeded: "成功", failed: "失败" },
  /** 节点作业（安装、启停、已安装服务操作） */
  nodeJob: {
    queued: "等待节点领取", leased: "节点执行中", succeeded: "已完成", failed: "失败", unknown: "结果待确认", expired: "未领取已过期",
    rolled_back: "已回退",
  },
  /** 主机接入凭证 */
  enrollment: { issued: "待接入", claimed: "待启动", online: "已确认", revoked: "已撤销", expired: "已过期" },
  /** Go Agent 节点 */
  agent: { registered: "已登记未上报", online: "在线", offline: "离线", disabled: "已停用", maintenance: "维护中" },
  /** 平台升级 */
  upgrade: { pending: "等待确认", queued: "排队", installing: "安装中", running: "安装中", succeeded: "成功", success: "成功", failed: "失败" },
  /** 资源申请 */
  resourceRequest: { requested: "待审批", assigned: "已分配", returned: "已归还", withdrawn: "已撤回", rejected: "已驳回" },
  /** 账号 */
  account: { active: "正常", must_change: "须改密", pending: "须改密", locked: "已锁定", disabled: "已停用" },
  /** 证书 */
  cert: { valid: "有效", expiring: "即将到期", expired: "已过期" },
  /** 服务检查 */
  check: { passed: "通过", warning: "警告", failed: "不通过", pending: "待配置", unchecked: "未检查", running: "检查中", error: "检查出错" },
  /** 告警事件 */
  alert: { open: "未处理", acknowledged: "已接手", resolved: "已关闭", silenced: "已静默" },
  /** 通用的启停 */
  toggle: { enabled: "已启用", disabled: "已停用" },
  /** 在线与连通 */
  online: { online: "在线", offline: "离线", unknown: "未知" },
};
