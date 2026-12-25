// 状态文案（DESIGN.md「状态与进度」）。页面显示的文字以这里为准，不另起名字；类别（颜色与形状）在 lib/status。
// 同一个业务状态在所有页面用同一个词；库里的拼写差异在这里归并（工程成功在库里是 sucess）。
export const status = {
  /** 交付工程：原接口（第 1 轨）与新接口（第 2 轨）两套取值 */
  project: {
    create: '未开始',
    preparation: '准备中',
    deploy: '部署中',
    check: '调测中',
    sucess: '成功',
    success: '成功',
    fail: '失败',
    draft: '未开始',
    planned: '已计划',
    approved: '已计划',
    running: '执行中',
    paused: '已暂停',
    stopped: '已停止',
    verifying: '验证中',
    verify_failed: '验证失败',
    pending_acceptance: '待验收',
    accepted: '已验收',
    failed: '失败',
    abandoned: '已放弃',
  },
  /** 工程的步骤（后端判定） */
  projectStep: {
    pending: '未开始',
    active: '进行中',
    done: '已完成',
    blocked: '未满足条件',
    skipped: '已跳过',
    failed: '失败',
    waived: '已豁免',
  },
  /** 工程里的服务与计划项 */
  projectService: {
    suspend: '未开始',
    inplan: '已计划',
    create: '已创建',
    run: '执行中',
    success: '成功',
    fail: '失败',
    cancel: '已取消',
    skipped: '已跳过',
    skipped_dependency: '因依赖失败跳过',
    dependency_failed: '因依赖失败跳过',
  },
  /** 工程的执行项 */
  projectItem: {
    waiting: '等待',
    dispatch: '派发中',
    watch: '执行中',
    held: '等待继续',
    success: '成功',
    fail: '失败',
    cancel: '已取消',
  },
  /** 执行内核的统一状态（模板部署、交付第 2 轨、运维作业） */
  execution: {
    pending: '待执行',
    queued: '排队中',
    running: '执行中',
    paused: '已暂停',
    succeeded: '成功',
    success: '成功',
    succeeded_with_warnings: '有告警的成功',
    failed: '失败',
    unconfirmed: '待核对',
    manual_intervention: '需人工处理',
    pending_manual_confirm: '待人工确认',
    held: '等待继续',
    waived: '已豁免',
    skipped: '已跳过',
    dependency_failed: '因依赖失败跳过',
    cancelled: '已取消',
    canceled: '已取消',
    cancelling: '终止中',
    timeout: '超时',
    timed_out: '超时',
  },
  /** 部署堆栈与步骤 */
  stack: {
    running: '执行中',
    success: '成功',
    fail: '失败',
    timeout: '超时',
    stop: '已终止',
    create: '已创建',
    dispatching: '派发中',
    unconfirmed: '结果待确认',
    waiting: '等待',
  },
  /** 数据库脚本步骤 */
  sqlStep: { success: '执行成功', skipped: '版本已执行，已跳过', fail: '失败' },
  /** 基础运维作业与目标主机 */
  opsJob: {
    running: '执行中',
    success: '成功',
    fail: '失败',
    queued: '排队中',
    canceled: '已取消',
    cancelled: '已取消',
  },
  /** 应用堆栈运维命令作业（含超时与未知态） */
  stackCommandJob: {
    queued: '排队中',
    running: '执行中',
    success: '成功',
    fail: '失败',
    canceled: '已取消',
    timeout: '超时',
    unknown: '未知',
  },
  /** 应用堆栈状态检查单行结果 */
  stackCheck: {
    missing: '没有结果',
    running: '检查中',
    passed: '通过',
    failed: '失败',
    timeout: '超时',
    unknown: '未知',
  },
  /** 脚本登记的节点同步确认状态 */
  scriptNodeSync: {
    included: '含当前摘要',
    missing: '未含当前摘要',
    stale: '回执已过期',
    unknown: '无有效回执',
  },
  /** 发布与节点任务 */
  release: {
    queued: '排队中',
    running: '执行中',
    succeeded: '成功',
    failed: '失败',
    cancelled: '已取消',
    cancelling: '终止中',
    pending: '等待中',
    waiting: '等待放行',
    skipped: '已跳过',
    uncertain: '结果待确认',
  },
  /** 变更与批次（历史只读记录，按 DESIGN.md「状态与进度」、页面设计「发布记录」显示原历史状态） */
  change: {
    submitted: '待审批',
    approved: '已批准',
    paused: '等待下一批',
    review: '待验收',
    running: '执行中',
    accepted: '已验收',
    rejected: '已驳回',
    failed: '失败',
    cancelled: '已取消',
    ready: '待执行',
    pending: '未开始',
    succeeded: '成功',
  },
  /** 编排运行与步骤 */
  workflowRun: {
    pending: '未开始',
    queued: '排队中',
    running: '执行中',
    waiting: '待通过',
    cancelling: '终止中',
    succeeded: '成功',
    failed: '失败',
    cancelled: '已取消',
  },
  workflowStep: {
    pending: '未开始',
    skipped: '已跳过',
    running: '执行中',
    waiting: '待通过',
    cancelling: '终止中',
    succeeded: '成功',
    failed: '失败',
    cancelled: '已取消',
  },
  /** 定时编排与单次触发记录 */
  schedule: { active: '启用中', paused: '已暂停', completed: '已完成', cancelled: '已取消' },
  scheduleOccurrence: {
    started: '已启动',
    skipped: '已跳过',
    blocked: '已阻断',
    pending: '未开始',
    failed: '失败',
  },
  /** 节点作业（安装、启停、已安装服务操作） */
  nodeJob: {
    queued: '等待节点领取',
    leased: '节点执行中',
    succeeded: '已完成',
    failed: '失败',
    unknown: '结果待确认',
    expired: '未领取已过期',
    rolled_back: '已回退',
  },
  /** Agent 维护（安装、升级、卸载） */
  nodeMaintenance: {
    queued: '等待节点领取',
    leased: '节点执行中',
    succeeded: '已完成',
    failed: '失败',
    rolled_back: '已回退到旧版本',
    expired: '超时未回执',
  },
  /** 平台装在节点上的文件 */
  managedFile: { present: '文件齐全', absent: '还没有装过', unavailable: '文件不完整' },
  /** 节点本地服务单元的状态（节点回执的 systemd 单元状态） */
  serviceUnit: {
    active: '运行中',
    inactive: '已停止',
    activating: '启动中',
    deactivating: '停止中',
    failed: '失败',
    reloading: '重载中',
    maintenance: '维护中',
  },
  /** 后台任务的最近失败（调度器任务带着错误时的状态） */
  schedulerFailure: {
    queued: '等待重试',
    running: '重试中',
    done: '后来成功',
    failed: '重试用完',
    reconcile: '待核对',
  },
  /** 节点间连通检查（源节点连接目标节点的 TCP 端口） */
  peerProbe: {
    queued: '等待节点领取',
    leased: '节点检查中',
    reachable: '可达',
    unreachable: '不可达',
    refused: '节点本地未许可',
    expired: '超时未回执',
  },
  /** 主机接入凭证 */
  enrollment: {
    issued: '待接入',
    claimed: '待启动',
    online: '已确认',
    revoked: '已撤销',
    expired: '已过期',
  },
  /** Go Agent 节点 */
  agent: {
    registered: '已登记未上报',
    online: '在线',
    offline: '离线',
    disabled: '已停用',
    maintenance: '维护中',
    retired: '已退服',
  },
  /** Salt 主控运行与登记状态 */
  saltMaster: {
    ok: '正常',
    online: '在线',
    running: '运行中',
    active: '正常',
    success: '正常',
    configured: '已登记',
    unknown: '未知',
    fail: '异常',
    failed: '异常',
    offline: '离线',
    stopped: '已停止',
  },
  /** 主机生命周期 */
  process: { running: '在运行', missing: '没有找到', unknown: '未知' },
  importRow: { create: '新增', update: '修改', same: '不变', error: '有错' },
  hostLifecycle: { planned: '规划中', active: '使用中', maintenance: '维护中', retired: '已退役' },
  /** 主机逐台巡检结果 */
  inspectionOutcome: {
    ok: '正常',
    timeout: '无应答',
    unregistered: '未登记',
    rejected: '已拒绝',
    disabled: '已停用',
    denied: '已禁止',
    forbidden: '无权限',
    duplicateReg: '重复登记',
    registered: '已登记',
    pending: '未检查',
    working: '检查中',
    failed: '读取失败',
    missing: '未返回',
    unchecked: '未检查',
  },
  /** 平台升级 */
  upgrade: {
    pending: '等待确认',
    waiting: '等待确认',
    queued: '排队',
    installing: '安装中',
    running: '安装中',
    succeeded: '成功',
    success: '成功',
    failed: '失败',
    fail: '失败',
  },
  /** 主机使用登记 */
  resourceRequest: {
    requested: '待审批',
    assigned: '使用中',
    returned: '已归还',
    withdrawn: '已撤回',
    rejected: '已驳回',
  },
  /** 账号 */
  account: {
    active: '正常',
    must_change: '须改密',
    pending: '须改密',
    locked: '已锁定',
    disabled: '已停用',
  },
  /** 访问令牌健康状态 */
  tokenHealth: { active: '有效', expiring: '即将到期', expired: '已过期', revoked: '已吊销' },
  /** 集成连接状态 */
  integration: {
    configured_tested: '已配置并测试通过',
    configured_untested: '已配置未测试',
    test_failed: '测试失败',
    unconfigured: '未配置',
  },
  /** 证书 */
  cert: {
    valid: '有效',
    ok: '有效',
    expiring: '即将到期',
    expiring_soon: '即将到期',
    expired: '已过期',
  },
  /** 交付服务检查与调测 */
  check: {
    passed: '通过',
    warning: '警告',
    failed: '不通过',
    pending: '待配置',
    unconfigured: '待配置',
    unchecked: '未检查',
    skipped: '未调测',
    running: '检查中',
    error: '检查出错',
    waived: '已豁免',
  },
  /** 监控服务检查结果 */
  checkVerdict: {
    pass: '通过',
    passed: '通过',
    succeeded: '通过',
    fail: '失败',
    failed: '失败',
    error: '异常',
    timeout: '超时',
    pending: '待运行',
    pending_config: '待配置',
    running: '运行中',
  },
  /** 交付部署前预检 */
  precheck: {
    passed: '通过',
    warning: '警告',
    failed: '不通过',
    waived: '已豁免',
    pending: '未检查',
  },
  /** 告警事件 */
  alert: {
    open: '待处理',
    acknowledged: '处理中',
    resolved: '已恢复',
    closed: '已关闭',
    silenced: '已静默',
  },
  /** 审计与操作日志结果及验签 */
  auditOutcome: { success: '成功', failure: '失败', failed: '失败', denied: '已拒绝' },
  auditSign: { verified: '签名有效', unsigned: '未签名', invalid: '签名无效' },
  /** 接口调用结果（保留 fail 与 error 的独立语义） */
  gatewayCall: {
    success: '成功',
    fail: '失败',
    error: '错误',
    denied: '已拒绝',
    rate_limited: '触发限流',
  },
  /** 运维脚本与版本脚本登记状态 */
  script: {
    draft: '草稿',
    unconfirmed: '待核对',
    pending_approval: '待登记',
    approved: '已登记',
    rejected: '已驳回',
    revoked: '已停用',
    unregistered: '未登记',
  },
  /** 版本对比差异动作 */
  diffAction: { added: '新增', changed: '变化', removed: '删除', unchanged: '未变' },
  /** 容器清单修订状态 */
  manifestRevision: {
    active: '当前生效',
    pending: '待确认提议',
    superseded: '历史修订',
    ignored: '已忽略',
  },
  /** 现网台账来源核实状态 */
  sourceVerification: { verified: '已核实', inferred: '推断', reconciled: '已核对' },
  /** 通用的启停 */
  toggle: { enabled: '已启用', disabled: '已停用' },
  /** 在线与连通 */
  online: { online: '在线', offline: '离线', unknown: '未知' },
}
