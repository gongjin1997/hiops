// 发布和主机接入的环境候选字段。
export const candidates = {
  application: "应用",
  environment: "部署目标",
  choose: (label: string) => `请选择${label}`,
  placeholder: (label: string) => `选择${label}`,
  forbidden: "没有读取环境设置的权限，请联系环境管理员",
  unavailable: "当前选项不可用",
  changed: (label: string) => `所选${label}已失效，请重新选择`,
  closed: "表单已失效，请在当前环境重新打开",
  more: "加载更多",
  loadingMore: "正在加载更多…",
  end: (n: number) => `已显示全部 ${n} 项`,
  failed: "读取失败，请重试",
  checkFailed: "无法核对所选项，请重试",
};
