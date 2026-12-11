// 运维平台中文文案词典（遵循 DESIGN.md 8.9 与 9.6，不直接散落硬编码）。

export const brand = {
  fullName: "Hand Infra OPS",
  zhFullName: "汉得基础架构运维平台",
  shortName: "运维平台",
  claim: "统一环境隔离、交付流水线与节点执行的企业级基础架构运维平台",
  highlights: [
    {
      title: "多环境严格隔离",
      desc: "按环境独立存储数据、配置与密钥，生产环境全程显式保护与变更审批。",
    },
    {
      title: "交付与发布全链路可追溯",
      desc: "从产品版本清单校验、现场预检、内核执行到不可变验收报告与现网台账。",
    },
    {
      title: "双通道统一节点治理",
      desc: "主机资产单一身份，按主机自动调度 Go Agent 或 Salt 通道并留存可验签审计。",
    },
  ],
};

export const envClassLabels = {
  production: { label: "生产", tone: "error" },
  staging: { label: "预发布", tone: "warning" },
  development: { label: "开发", tone: "success" },
  custom: { label: "自定义", tone: "neutral" },
};

export const commonCopy = {
  loading: "正在读取…",
  refresh: "刷新",
  reset: "重置",
  search: "搜索",
  save: "保存",
  cancel: "取消",
  confirm: "确认",
  close: "关闭",
  create: "新建",
  edit: "编辑",
  delete: "删除",
  view: "查看",
  export: "导出",
  import: "导入",
  copy: "复制",
  copied: "已复制",
  empty: "暂无数据",
  noMatch: "未找到匹配的数据",
  loadError: "读取失败",
  retry: "重试",
  forbiddenTitle: "没有权限访问此页面",
  forbiddenDesc: "当前账号缺少查看此页面的权限，请联系环境管理员或平台管理员开通。",
  backHome: "回到运维总览",
  envInaccessibleTitle: "此环境已不可访问",
  envInaccessibleDesc: "你已不是该环境的成员，或环境已被删除。",
  notFoundTitle: "页面不存在",
  notFoundDesc: "地址可能已经变更，可以通过全局搜索找到新位置。",
  globalScope: "全局",
  yes: "是",
  no: "否",
  dash: "—",
  setMask: "已设置",
  notSet: "未设置",
};

export const shortcuts = [
  { keys: "Ctrl K / ⌘ K", desc: "打开全局搜索（支持输入旧菜单名）" },
  { keys: "Esc", desc: "关闭当前对话框、抽屉或弹出面板" },
  { keys: "↑ / ↓ / Enter", desc: "在搜索结果与菜单项中移动并打开" },
  { keys: "Alt ↑ / Alt ↓", desc: "在步骤编排器中上移或下移选中步骤" },
  { keys: "Ctrl S / ⌘ S", desc: "在模板编辑器中保存当前版本" },
];
