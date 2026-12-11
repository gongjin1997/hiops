// 全站懒加载路由分发器（覆盖 12 个一级 + 42 个四字二级菜单及全部别名路径与子页，DESIGN.md 2.3 & 2.8）。
import React, { lazy, Suspense } from "react";
import { EmptyState, LoadingSkeleton, PageCard } from "../components";
import { AppShell } from "./AppShell";
import { useAuth } from "../lib/auth";
import { useRouter } from "../lib/router";
import { commonCopy } from "../i18n/zh-CN";

const OverviewPage = lazy(() => import("../features/home/OverviewPage"));
const ApprovalsPage = lazy(() => import("../features/approvals/ApprovalsPage"));
const AccountPage = lazy(() => import("../features/auth/AccountPage"));
const ComponentsShowcase = lazy(() => import("./ComponentsShowcase"));

// Delivery (P6-04)
const ProjectsPage = lazy(() => import("../features/delivery/ProjectsPage"));
const ProjectCreatePage = lazy(() => import("../features/delivery/ProjectCreatePage"));
const ProjectDetailPage = lazy(() => import("../features/delivery/ProjectDetailPage"));
const ParamsPage = lazy(() => import("../features/delivery/ParamsPage"));
const ArtifactRulesPage = lazy(() => import("../features/delivery/RulesCatalogPage").then((m) => ({ default: m.ArtifactRulesPage })));
const ServiceCatalogPage = lazy(() => import("../features/delivery/RulesCatalogPage").then((m) => ({ default: m.ServiceCatalogPage })));

// Release & Workflows (P6-06, P6-07)
const ReleasesPage = lazy(() => import("../features/release/ReleasesPage"));
const ChangesPage = lazy(() => import("../features/release/ChangesPage"));
const WorkflowsPage = lazy(() => import("../features/release/WorkflowsPage"));
const SchedulesPage = lazy(() => import("../features/release/SchedulesPage"));

// Apps Deploy (P6-08)
const TemplatesPage = lazy(() => import("../features/apps/TemplatesPage"));
const TemplateEditorPage = lazy(() => import("../features/apps/TemplateEditorPage"));
const ComponentsPage = lazy(() => import("../features/apps/ComponentsPage"));
const StacksPage = lazy(() => import("../features/apps/StacksPage"));

// Assets (P6-09)
const HostsPage = lazy(() => import("../features/assets/HostsPage"));
const NodesPage = lazy(() => import("../features/assets/NodesPage"));
const TopologyPage = lazy(() => import("../features/assets/TopologyPage"));
const ProcessesPage = lazy(() => import("../features/assets/GroupsProcessesPage").then((m) => ({ default: m.ProcessesPage })));
const DynamicGroupsPage = lazy(() => import("../features/assets/GroupsProcessesPage").then((m) => ({ default: m.DynamicGroupsPage })));
const ModelsPage = lazy(() => import("../features/assets/ModelsPage"));

// Config (P6-10)
const ConfigCenterPage = lazy(() => import("../features/config/ConfigCenterPage"));
const ConfigFilesPage = lazy(() => import("../features/config/ConfigFilesPage"));
const MasterDataPage = lazy(() => import("../features/config/MasterDataPage"));
const DictionariesPage = lazy(() => import("../features/config/DictionariesPage"));

// Ops (P6-11)
const DispatchCollectPage = lazy(() => import("../features/ops/DispatchCollectPage"));
const CommandExecPage = lazy(() => import("../features/ops/CommandExecPage"));
const ExecutionsPage = lazy(() => import("../features/ops/ExecutionsPage"));
const ScriptsPage = lazy(() => import("../features/ops/ScriptsPage"));
const SoftwareRepoPage = lazy(() => import("../features/ops/SoftwareAccountsPage").then((m) => ({ default: m.SoftwareRepoPage })));
const OpsAccountsPage = lazy(() => import("../features/ops/SoftwareAccountsPage").then((m) => ({ default: m.OpsAccountsPage })));

// API Gateway (P6-12)
const ApiListPage = lazy(() => import("../features/api/ApiListPage"));
const RoutesUpstreamsPage = lazy(() => import("../features/api/RoutesUpstreamsPage"));
const CallsPage = lazy(() => import("../features/api/CallsPage"));

// Monitor & Audit (P6-13)
const AlertsPage = lazy(() => import("../features/monitor/AlertsPage"));
const MetricsPage = lazy(() => import("../features/monitor/MetricsPage"));
const ChecksPage = lazy(() => import("../features/monitor/ChecksPage"));
const AuditPage = lazy(() => import("../features/monitor/AuditPage"));

// System Admin (P6-15)
const EnvironmentsPage = lazy(() => import("../features/admin/EnvironmentsPage"));
const EnvDetailPage = lazy(() => import("../features/admin/EnvDetailPage"));
const UsersPage = lazy(() => import("../features/admin/UsersRolesPage").then((m) => ({ default: m.UsersPage })));
const RolesPage = lazy(() => import("../features/admin/UsersRolesPage").then((m) => ({ default: m.RolesPage })));
const TokensPage = lazy(() => import("../features/admin/TokensMenusPage").then((m) => ({ default: m.TokensPage })));
const MenusPage = lazy(() => import("../features/admin/TokensMenusPage").then((m) => ({ default: m.MenusPage })));
const IntegrationsPage = lazy(() => import("../features/admin/IntegrationsPage"));
const OpLogsPage = lazy(() => import("../features/admin/OpLogsUpgradePage").then((m) => ({ default: m.OpLogsPage })));
const UpgradePage = lazy(() => import("../features/admin/OpLogsUpgradePage").then((m) => ({ default: m.UpgradePage })));

function matchRoute(pathname, activeEnvId) {
  if (pathname === "/console/components") {
    return { element: <ComponentsShowcase />, crumbs: [{ label: "设计规范" }, { label: "组件总览" }] };
  }
  if (pathname === "/account" || pathname.startsWith("/account/")) {
    const sec = pathname.replace(/^\/account\/?/, "").split("/")[0] || "profile";
    return { element: <AccountPage section={sec} />, crumbs: [{ label: "个人账号" }] };
  }

  // 平台级系统管理路由
  if (pathname === "/console/admin" || pathname === "/console/admin/environments") {
    return { element: <EnvironmentsPage />, crumbs: [{ label: "系统管理" }, { label: "环境管理" }] };
  }
  const envDetail = pathname.match(/^\/console\/admin\/environments\/([^/]+)(?:\/([^/]+))?/);
  if (envDetail) {
    const targetEnv = decodeURIComponent(envDetail[1]);
    const sec = envDetail[2] || "members";
    return {
      element: <EnvDetailPage envId={targetEnv} section={sec} />,
      crumbs: [
        { label: "系统管理" },
        { label: "环境管理", to: "/console/admin/environments" },
        { label: targetEnv },
      ],
    };
  }
  if (pathname.startsWith("/console/admin/users")) return { element: <UsersPage />, crumbs: [{ label: "系统管理" }, { label: "用户管理" }] };
  if (pathname.startsWith("/console/admin/roles")) return { element: <RolesPage />, crumbs: [{ label: "系统管理" }, { label: "角色权限" }] };
  if (pathname.startsWith("/console/admin/tokens")) return { element: <TokensPage />, crumbs: [{ label: "系统管理" }, { label: "访问令牌" }] };
  if (pathname.startsWith("/console/admin/menus") || pathname.startsWith("/console/admin/navigation")) {
    return { element: <MenusPage />, crumbs: [{ label: "系统管理" }, { label: "菜单管理" }] };
  }
  if (pathname.startsWith("/console/admin/integrations")) return { element: <IntegrationsPage />, crumbs: [{ label: "系统管理" }, { label: "集成配置" }] };
  if (pathname.startsWith("/console/admin/oplogs") || pathname.startsWith("/console/admin/operation-log")) {
    return { element: <OpLogsPage />, crumbs: [{ label: "系统管理" }, { label: "操作日志" }] };
  }
  if (pathname.startsWith("/console/admin/upgrade")) return { element: <UpgradePage />, crumbs: [{ label: "系统管理" }, { label: "平台升级" }] };

  // 环境内业务路由
  const envMatch = pathname.match(/^\/console\/env\/([^/]+)(?:\/(.*))?$/);
  if (envMatch) {
    const envEnc = envMatch[1];
    const rest = (envMatch[2] || "home").replace(/\/+$/, "");
    const base = `/console/env/${envEnc}`;

    if (rest === "" || rest === "home") return { element: <OverviewPage />, crumbs: [{ label: "运维总览" }] };
    if (rest === "approvals") return { element: <ApprovalsPage />, crumbs: [{ label: "审批中心" }] };
    if (rest === "audit") return { element: <AuditPage />, crumbs: [{ label: "审计日志" }] };

    // 交付管理
    if (rest === "delivery" || rest === "delivery/projects") return { element: <ProjectsPage />, crumbs: [{ label: "交付管理" }, { label: "交付工程" }] };
    if (rest === "delivery/projects/new") {
      return {
        element: <ProjectCreatePage />,
        crumbs: [{ label: "交付管理" }, { label: "交付工程", to: `${base}/delivery/projects` }, { label: "新建工程" }],
      };
    }
    const projMatch = rest.match(/^delivery\/projects\/([^/]+)/);
    if (projMatch) {
      return {
        element: <ProjectDetailPage projectId={decodeURIComponent(projMatch[1])} />,
        crumbs: [{ label: "交付管理" }, { label: "交付工程", to: `${base}/delivery/projects` }, { label: decodeURIComponent(projMatch[1]) }],
      };
    }
    if (rest.startsWith("delivery/params")) {
      const sub = rest.split("/")[2] || "environment";
      return { element: <ParamsPage initialTab={sub} />, crumbs: [{ label: "交付管理" }, { label: "工程参数" }] };
    }
    if (rest.startsWith("delivery/rules") || rest.startsWith("delivery/artifact-rules")) {
      return { element: <ArtifactRulesPage />, crumbs: [{ label: "交付管理" }, { label: "制品规则" }] };
    }
    if (rest.startsWith("delivery/catalog") || rest.startsWith("delivery/service-catalog")) {
      return { element: <ServiceCatalogPage />, crumbs: [{ label: "交付管理" }, { label: "服务目录" }] };
    }

    // 发布管理
    if (rest === "release" || rest.startsWith("release/releases")) return { element: <ReleasesPage />, crumbs: [{ label: "发布管理" }, { label: "发布记录" }] };
    if (rest.startsWith("release/changes")) return { element: <ChangesPage />, crumbs: [{ label: "发布管理" }, { label: "变更管理" }] };
    if (rest.startsWith("release/workflows")) return { element: <WorkflowsPage />, crumbs: [{ label: "发布管理" }, { label: "编排流程" }] };
    if (rest.startsWith("release/schedules")) return { element: <SchedulesPage />, crumbs: [{ label: "发布管理" }, { label: "定时任务" }] };

    // 应用部署
    if (rest === "apps" || rest === "apps/templates") return { element: <TemplatesPage />, crumbs: [{ label: "应用部署" }, { label: "部署模板" }] };
    if (rest === "apps/templates/new") {
      return {
        element: <TemplateEditorPage templateId="new" />,
        crumbs: [{ label: "应用部署" }, { label: "部署模板", to: `${base}/apps/templates` }, { label: "新建模板" }],
      };
    }
    const tplMatch = rest.match(/^apps\/templates\/([^/]+)/);
    if (tplMatch) {
      return {
        element: <TemplateEditorPage templateId={decodeURIComponent(tplMatch[1])} />,
        crumbs: [{ label: "应用部署" }, { label: "部署模板", to: `${base}/apps/templates` }, { label: "编辑模板" }],
      };
    }
    if (rest.startsWith("apps/components")) return { element: <ComponentsPage />, crumbs: [{ label: "应用部署" }, { label: "组件模板" }] };
    if (rest.startsWith("apps/stacks")) return { element: <StacksPage />, crumbs: [{ label: "应用部署" }, { label: "部署堆栈" }] };

    // 资产管理
    if (rest === "assets" || rest.startsWith("assets/hosts")) return { element: <HostsPage />, crumbs: [{ label: "资产管理" }, { label: "主机资产" }] };
    if (rest.startsWith("assets/nodes")) {
      const sub = rest.split("/")[2] || "agents";
      return { element: <NodesPage initialTab={sub} />, crumbs: [{ label: "资产管理" }, { label: "执行节点" }] };
    }
    if (rest.startsWith("assets/topology")) return { element: <TopologyPage />, crumbs: [{ label: "资产管理" }, { label: "业务拓扑" }] };
    if (rest.startsWith("assets/processes")) return { element: <ProcessesPage />, crumbs: [{ label: "资产管理" }, { label: "进程管理" }] };
    if (rest.startsWith("assets/groups")) return { element: <DynamicGroupsPage />, crumbs: [{ label: "资产管理" }, { label: "动态分组" }] };
    if (rest.startsWith("assets/models")) return { element: <ModelsPage />, crumbs: [{ label: "资产管理" }, { label: "资产模型" }] };

    // 配置管理
    if (rest === "config" || rest.startsWith("config/items")) return { element: <ConfigCenterPage />, crumbs: [{ label: "配置管理" }, { label: "配置中心" }] };
    if (rest.startsWith("config/files")) return { element: <ConfigFilesPage />, crumbs: [{ label: "配置管理" }, { label: "配置文件" }] };
    if (rest.startsWith("config/masterdata") || rest.startsWith("config/master-data")) return { element: <MasterDataPage />, crumbs: [{ label: "配置管理" }, { label: "基础数据" }] };
    if (rest.startsWith("config/dictionaries") || rest.startsWith("config/dictionary")) return { element: <DictionariesPage />, crumbs: [{ label: "配置管理" }, { label: "数据字典" }] };

    // 运维作业
    if (rest === "ops" || rest.startsWith("ops/dispatch")) return { element: <DispatchCollectPage mode="dispatch" />, crumbs: [{ label: "运维作业" }, { label: "文件分发" }] };
    if (rest.startsWith("ops/collect")) return { element: <DispatchCollectPage mode="collect" />, crumbs: [{ label: "运维作业" }, { label: "文件收集" }] };
    if (rest.startsWith("ops/command")) return { element: <CommandExecPage />, crumbs: [{ label: "运维作业" }, { label: "命令执行" }] };
    if (rest.startsWith("ops/records") || rest.startsWith("ops/runs")) return { element: <ExecutionsPage />, crumbs: [{ label: "运维作业" }, { label: "执行记录" }] };
    if (rest.startsWith("ops/scripts")) return { element: <ScriptsPage />, crumbs: [{ label: "运维作业" }, { label: "脚本仓库" }] };
    if (rest.startsWith("ops/software") || rest.startsWith("ops/packages")) return { element: <SoftwareRepoPage />, crumbs: [{ label: "运维作业" }, { label: "软件仓库" }] };
    if (rest.startsWith("ops/accounts")) return { element: <OpsAccountsPage />, crumbs: [{ label: "运维作业" }, { label: "执行账号" }] };

    // 接口管理
    if (rest === "api" || rest.startsWith("api/apis")) return { element: <ApiListPage />, crumbs: [{ label: "接口管理" }, { label: "接口列表" }] };
    if (rest.startsWith("api/routes")) return { element: <RoutesUpstreamsPage />, crumbs: [{ label: "接口管理" }, { label: "接口路由" }] };
    if (rest.startsWith("api/calls")) return { element: <CallsPage />, crumbs: [{ label: "接口管理" }, { label: "调用记录" }] };

    // 监控告警
    if (rest === "monitor" || rest.startsWith("monitor/alerts")) return { element: <AlertsPage />, crumbs: [{ label: "监控告警" }, { label: "告警事件" }] };
    if (rest.startsWith("monitor/metrics")) return { element: <MetricsPage />, crumbs: [{ label: "监控告警" }, { label: "运行指标" }] };
    if (rest.startsWith("monitor/checks")) return { element: <ChecksPage />, crumbs: [{ label: "监控告警" }, { label: "服务检查" }] };
  }

  return {
    crumbs: [{ label: commonCopy.notFoundTitle }],
    element: (
      <PageCard>
        <EmptyState
          page
          icon="search"
          title={commonCopy.notFoundTitle}
          desc={commonCopy.notFoundDesc}
          action={
            <a href={`/console/env/${encodeURIComponent(activeEnvId || "main")}/home`} className="btn primary">
              {commonCopy.backHome}
            </a>
          }
        />
      </PageCard>
    ),
  };
}

export function ConsoleRoutes() {
  const { pathname } = useRouter();
  const { activeEnvId } = useAuth();
  const matched = matchRoute(pathname, activeEnvId);

  return (
    <AppShell crumbs={matched.crumbs}>
      <Suspense fallback={<PageCard><LoadingSkeleton rows={6} /></PageCard>}>
        {matched.element}
      </Suspense>
    </AppShell>
  );
}
