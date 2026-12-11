// 路由与导航单一清单（DESIGN.md 2.3 & 2.10，精确匹配后端 internal/iam/menu/navigation.go 的 12 个一级 + 42 个四字二级菜单）。
// 侧栏、面包屑、文档标题与全局搜索（含旧菜单别名）全部从这里派生。

export const NAV_GROUPS = [
  {
    key: "overview",
    name: "运维总览",
    icon: "home",
    scope: "environment",
    segment: "home",
    aliases: ["工作台", "首页", "门户"],
  },
  {
    key: "approvals",
    name: "审批中心",
    icon: "approve",
    scope: "environment",
    segment: "approvals",
    aliases: ["高危审批", "待我审批", "审批单"],
  },
  {
    key: "delivery",
    name: "交付管理",
    icon: "box",
    scope: "environment",
    segment: "delivery",
    children: [
      { key: "delivery.projects", name: "交付工程", segment: "delivery/projects", aliases: ["工程管理", "交付流水线", "产品版本", "现网台账"] },
      { key: "delivery.params", name: "工程参数", segment: "delivery/params", aliases: ["环境参数", "服务参数", "规格参数", "证书管理", "参数历史"] },
      { key: "delivery.rules", name: "制品规则", segment: "delivery/rules", altSegments: ["delivery/artifact-rules"], aliases: ["路径规则", "齐套规则"] },
      { key: "delivery.catalog", name: "服务目录", segment: "delivery/catalog", altSegments: ["delivery/service-catalog"], aliases: ["服务配置", "检查项"] },
    ],
  },
  {
    key: "release",
    name: "发布管理",
    icon: "rocket",
    scope: "environment",
    segment: "release",
    children: [
      { key: "release.releases", name: "发布记录", segment: "release/releases", aliases: ["软件发布", "主机软件"] },
      { key: "release.changes", name: "变更管理", segment: "release/changes", aliases: ["变更单", "受保护发布"] },
      { key: "release.workflows", name: "编排流程", segment: "release/workflows", aliases: ["工作流", "编排运行"] },
      { key: "release.schedules", name: "定时任务", segment: "release/schedules", aliases: ["计划任务", "周期调度"] },
    ],
  },
  {
    key: "deploy",
    name: "应用部署",
    icon: "layers",
    scope: "environment",
    segment: "apps",
    children: [
      { key: "deploy.templates", name: "部署模板", segment: "apps/templates", aliases: ["我的模板", "运行组", "模板编排"] },
      { key: "deploy.components", name: "组件模板", segment: "apps/components", aliases: ["组件管理", "元模型"] },
      { key: "deploy.stacks", name: "部署堆栈", segment: "apps/stacks", aliases: ["我的堆栈", "堆栈运维", "运行组堆栈"] },
    ],
  },
  {
    key: "assets",
    name: "资产管理",
    icon: "server",
    scope: "environment",
    segment: "assets",
    children: [
      { key: "assets.hosts", name: "主机资产", segment: "assets/hosts", aliases: ["资源管理", "主机列表", "资源看板"] },
      { key: "assets.nodes", name: "执行节点", segment: "assets/nodes", aliases: ["Agent", "Salt管理", "节点巡检", "Minion归属"] },
      { key: "assets.topology", name: "业务拓扑", segment: "assets/topology", aliases: ["业务管理", "资源分组", "区域规则"] },
      { key: "assets.processes", name: "进程管理", segment: "assets/processes", aliases: ["进程列表"] },
      { key: "assets.groups", name: "动态分组", segment: "assets/groups", aliases: ["主机组"] },
      { key: "assets.models", name: "资产模型", segment: "assets/models", aliases: ["模型管理", "模型拓扑", "关联类型"] },
    ],
  },
  {
    key: "config",
    name: "配置管理",
    icon: "sliders",
    scope: "environment",
    segment: "config",
    children: [
      { key: "config.items", name: "配置中心", segment: "config/items", aliases: ["配置分组", "参数组"] },
      { key: "config.files", name: "配置文件", segment: "config/files", aliases: ["应用配置", "配置快照"] },
      { key: "config.masterdata", name: "基础数据", segment: "config/masterdata", altSegments: ["config/master-data"], aliases: ["数据源", "区域与安全域"] },
      { key: "config.dictionaries", name: "数据字典", segment: "config/dictionaries", altSegments: ["config/dictionary"], aliases: ["系统字典", "交付字典", "高危脚本规则"] },
    ],
  },
  {
    key: "ops",
    name: "运维作业",
    icon: "terminal",
    scope: "environment",
    segment: "ops",
    children: [
      { key: "ops.dispatch", name: "文件分发", segment: "ops/dispatch", aliases: ["下发文件"] },
      { key: "ops.collect", name: "文件收集", segment: "ops/collect", aliases: ["拉取文件"] },
      { key: "ops.command", name: "命令执行", segment: "ops/command", altSegments: ["ops/commands"], aliases: ["脚本执行", "快速执行"] },
      { key: "ops.records", name: "执行记录", segment: "ops/records", altSegments: ["ops/runs"], aliases: ["任务列表", "作业历史"] },
      { key: "ops.scripts", name: "脚本仓库", segment: "ops/scripts", aliases: ["脚本管理", "脚本审批"] },
      { key: "ops.software", name: "软件仓库", segment: "ops/software", altSegments: ["ops/packages"], aliases: ["制品库", "软件包"] },
      { key: "ops.accounts", name: "执行账号", segment: "ops/accounts", aliases: ["用户配置", "系统账号"] },
    ],
  },
  {
    key: "gateway",
    name: "接口管理",
    icon: "link",
    scope: "environment",
    segment: "api",
    children: [
      { key: "gateway.apis", name: "接口列表", segment: "api/apis", aliases: ["API管理", "API权限"] },
      { key: "gateway.routes", name: "接口路由", segment: "api/routes", aliases: ["上游服务", "路由规则"] },
      { key: "gateway.calls", name: "调用记录", segment: "api/calls", aliases: ["接口调用日志"] },
    ],
  },
  {
    key: "observe",
    name: "监控告警",
    icon: "activity",
    scope: "environment",
    segment: "monitor",
    children: [
      { key: "observe.alerts", name: "告警事件", segment: "monitor/alerts", aliases: ["异常事件", "事件中心"] },
      { key: "observe.metrics", name: "运行指标", segment: "monitor/metrics", aliases: ["业务指标", "接口延迟"] },
      { key: "observe.checks", name: "服务检查", segment: "monitor/checks", aliases: ["周期检查", "健康检查"] },
    ],
  },
  {
    key: "audit",
    name: "审计日志",
    icon: "shield",
    scope: "environment",
    segment: "audit",
    aliases: ["操作审计", "环境审计"],
  },
  {
    key: "system",
    name: "系统管理",
    icon: "settings",
    scope: "platform",
    segment: "admin",
    children: [
      { key: "system.environments", name: "环境管理", segment: "admin/environments", aliases: ["环境设置", "环境权限", "成员管理"] },
      { key: "system.users", name: "用户管理", segment: "admin/users", aliases: ["用户组", "服务账号", "账号管理"] },
      { key: "system.roles", name: "角色权限", segment: "admin/roles", aliases: ["角色管理", "权限管理"] },
      { key: "system.tokens", name: "访问令牌", segment: "admin/tokens", aliases: ["令牌管理"] },
      { key: "system.menus", name: "菜单管理", segment: "admin/menus", altSegments: ["admin/navigation"], aliases: ["栏目管理", "导航设置"] },
      { key: "system.integrations", name: "集成配置", segment: "admin/integrations", aliases: ["对象存储", "镜像仓库", "单点登录", "安全设置", "K8s集群"] },
      { key: "system.oplogs", name: "操作日志", segment: "admin/oplogs", altSegments: ["admin/operation-log"], aliases: ["系统日志", "平台操作日志"] },
      { key: "system.upgrade", name: "平台升级", segment: "admin/upgrade", aliases: ["系统升级", "升级遗留"] },
    ],
  },
];

// 扁平化的全部可搜索导航条目
export const ALL_NAV_LEAVES = NAV_GROUPS.flatMap((group) => {
  if (!group.children) {
    return [{
      key: group.key,
      groupKey: group.key,
      groupName: null,
      name: group.name,
      scope: group.scope,
      segment: group.segment,
      altSegments: [],
      aliases: group.aliases || [],
    }];
  }
  return group.children.map((child) => ({
    key: child.key,
    groupKey: group.key,
    groupName: group.name,
    name: child.name,
    scope: group.scope,
    segment: child.segment,
    altSegments: child.altSegments || [],
    aliases: child.aliases || [],
  }));
});

export function buildNavPath(leaf, envId = "main") {
  if (leaf.scope === "platform") return `/console/${leaf.segment}`;
  return `/console/env/${encodeURIComponent(envId || "main")}/${leaf.segment}`;
}

export function matchNavLeaf(pathname) {
  if (pathname === "/console/components") {
    return { key: "components", groupName: "设计规范", name: "组件总览", scope: "platform", segment: "components" };
  }
  if (pathname === "/account" || pathname.startsWith("/account/")) {
    return { key: "account", groupName: null, name: "个人账号", scope: "platform", segment: "account" };
  }
  let rest = "";
  let isPlatform = false;
  const envMatch = pathname.match(/^\/console\/env\/[^/]+\/(.+)$/);
  if (envMatch) {
    rest = envMatch[1];
  } else if (pathname.startsWith("/console/admin")) {
    rest = pathname.replace(/^\/console\//, "");
    isPlatform = true;
  } else {
    return null;
  }
  for (const leaf of ALL_NAV_LEAVES) {
    if ((leaf.scope === "platform") !== isPlatform) continue;
    const candidates = [leaf.segment, ...(leaf.altSegments || [])];
    for (const seg of candidates) {
      if (rest === seg || rest.startsWith(`${seg}/`)) {
        return leaf;
      }
    }
  }
  return null;
}

export function findIconByKey(key) {
  const g = NAV_GROUPS.find((item) => item.key === key);
  return g?.icon || "circle";
}
