// 系统管理分组的文案（DESIGN.md 7.7、7.10、7.17）。
export const admin = {
  opLog: {
    search: "搜索动作、对象或操作人",
    outcome: "结果",
    outcomes: { success: "成功", failure: "失败", denied: "已拒绝" } as Record<string, string>,
    cols: { time: "时间", actor: "主体", action: "动作", object: "对象", outcome: "结果", source: "来源地址", actions: "操作" },
    detail: "详情",
    drawerTitle: (action: string) => `操作日志 · ${action}`,
    emptyTitle: "暂无操作日志",
    emptyDesc: "平台上的系统操作、登录与账号事件会记录在这里。",
    noMatch: "未找到匹配的操作日志",
    requestId: "请求编号",
    sign: "签名校验",
    signStatus: { verified: "签名有效", unsigned: "未签名", invalid: "签名无效" } as Record<string, string>,
    signAlgorithm: "签名算法",
    data: "操作数据",
    redactedNote: "参数里的敏感字段已脱敏。",
    actorType: { user: "用户", service_account: "服务账号", personal_token: "个人令牌", system: "系统", node: "节点" } as Record<string, string>,
    totalCapped: (n: string) => `超过 ${n} 条`,
    export: "导出",
  },
};
