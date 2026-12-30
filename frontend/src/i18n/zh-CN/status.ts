// 状态文案（DESIGN.md「状态与进度」）。页面显示的文字以这里为准，不另起名字；类别（颜色与形状）在 lib/status。
export const status = {
  /** 交付工程 */
  project: {
    draft: '未开始',
    planned: '已生成计划',
    running: '执行中',
    stopped: '已停止',
    pending_verification: '待调测',
    verifying: '调测中',
    verify_failed: '调测失败',
    pending_acceptance: '待验收',
    accepted: '已验收',
    failed: '失败',
    abandoned: '已放弃',
  },
  /** 执行内核的统一状态（模板部署、交付、运维作业） */
  execution: {
    pending: '待执行',
    queued: '排队中',
    pending_config: '待配置',
    running: '执行中',
    paused: '已暂停',
    succeeded: '成功',
    success: '成功',
    succeeded_with_warnings: '有告警的成功',
    failed: '失败',
    unconfirmed: '待核对',
    manual_intervention: '需人工处理',
    unavailable: '执行不可用',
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
    unconfirmed: '待核对',
  },
  /** 编排运行与步骤 */
  workflowRun: {
    pending: '未开始',
    queued: '排队中',
    running: '执行中',
    waiting: '等待中',
    cancelling: '终止中',
    succeeded: '成功',
    failed: '失败',
    cancelled: '已取消',
  },
  workflowStep: {
    unconfirmed: '待核对',
    pending: '未开始',
    skipped: '已跳过',
    running: '执行中',
    waiting: '等待中',
    cancelling: '终止中',
    succeeded: '成功',
    failed: '失败',
    cancelled: '已取消',
  },
  /** 定时编排与单次触发记录 */
  /** 登记项的开关：服务检查、接口、接口路由、上游服务、步骤组件 */
  switch: { active: '已启用', disabled: '已停用', pending_config: '待配置' },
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
  /** hiops-agent 节点 */
  agent: {
    registered: '已登记未上报',
    online: '在线',
    offline: '离线',
    disabled: '已停用',
    maintenance: '维护中',
    retired: '已退服',
  },
  /** 主机生命周期 */
  process: { running: '在运行', missing: '没有找到', unknown: '未知' },
  importRow: { create: '新增', update: '修改', same: '不变', error: '有错' },
  hostLifecycle: { planned: '规划中', active: '使用中', maintenance: '维护中', retired: '已退役' },
  /** 巡检一台主机的结论，和页面自己的进度 */
  inspection: {
    online: '在线',
    offline: '离线',
    none: '未接入',
    disabled: '已停用',
    gone: '已退役或删除',
    pending: '未检查',
    working: '检查中',
    failed: '没有读到',
  },
  inspectionFile: { match: '一致', mismatch: '不一致', missing: '文件不存在', unchecked: '未核对' },
  /** 平台升级 */
  upgrade: {
    waiting: '待确认',
    queued: '排队安装',
    running: '安装中',
    success: '成功',
    fail: '失败',
    canceled: '已放弃',
  },
  /** 主机使用登记 */
  hostUse: { using: '使用中', returned: '已归还' },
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
    pending: '未调测',
    unconfigured: '未配置检查',
    unchecked: '未检查',
    skipped: '已跳过',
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
    approved: '已登记',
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
}
