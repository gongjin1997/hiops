// 导航清单（DESIGN.md「导航」）：侧栏、面包屑、文档标题、全局搜索都从这里生成。
// 地址以 docs/design/页面设计.md 为准；backendKey 对应 /api/v1/me/navigation 的菜单键（可见性和菜单管理改过的显示名称来自服务端）。
import { deploymentSections, quickReleasePermissions } from '@/lib/env/sections'
import type { LucideIcon } from 'lucide-react'
import {
  Activity,
  Box,
  House,
  Layers,
  Link,
  Server,
  Settings,
  ShieldCheck,
  SlidersHorizontal,
  SquareTerminal,
} from 'lucide-react'
import { msg } from '@/i18n'

export type NavScope = 'env' | 'platform'

export interface NavLeaf {
  /** 前端的键（文案、别名用），如 delivery.projects */
  key: string
  backendKey: string
  label: string
  /** 相对路径：环境内页面相对 /console/env/{env}/，平台页面相对 /console/admin/ */
  path: string
  perms: string[]
  aliases: string[]
}

export interface NavGroup {
  key: string
  backendKey: string
  label: string
  icon: LucideIcon
  scope: NavScope
  /** 没有子项的一级菜单（运维总览、审计日志）直接是页面 */
  path?: string
  perms?: string[]
  children?: NavLeaf[]
  aliases?: string[]
}

const N = msg.shell.nav
const A = msg.shell.aliases

const leaf = (key: keyof typeof N, backendKey: string, path: string, perms: string[]): NavLeaf => ({
  key,
  backendKey,
  label: N[key],
  path,
  perms,
  aliases: A[key] ?? [],
})

export const NAV: NavGroup[] = [
  {
    key: 'home',
    backendKey: 'overview',
    label: N.home,
    icon: House,
    scope: 'env',
    path: 'home',
    perms: [],
    aliases: A.home,
  },
  {
    key: 'delivery',
    backendKey: 'delivery',
    label: N.delivery,
    icon: Box,
    scope: 'env',
    children: [
      leaf('delivery.projects', 'delivery.projects', 'delivery/projects', [
        'delivery.project:read',
      ]),
      leaf('delivery.ledger', 'delivery.ledger', 'delivery/ledger', ['delivery.project:read']),
      leaf('delivery.versions', 'delivery.versions', 'delivery/versions', [
        'delivery.project:read',
      ]),
      leaf('delivery.params', 'delivery.params', 'delivery/params', ['delivery.param:read']),
      leaf('delivery.catalog', 'delivery.catalog', 'delivery/service-catalog', [
        'delivery.project:read',
      ]),
    ],
  },
  {
    key: 'apps',
    backendKey: 'deploy',
    label: N.apps,
    icon: Layers,
    scope: 'env',
    children: [
      leaf('apps.templates', 'deploy.templates', 'apps/templates', ['deploy.template:read']),
      leaf('apps.workflows', 'deploy.workflows', 'apps/workflows', ['flow.workflow:read']),
      leaf('apps.records', 'deploy.records', 'apps/records', ['deploy.record:read']),
    ],
  },
  {
    key: 'assets',
    backendKey: 'assets',
    label: N.assets,
    icon: Server,
    scope: 'env',
    children: [
      leaf('assets.hosts', 'assets.hosts', 'assets/hosts', ['cmdb.asset:read']),
      leaf('assets.nodes', 'assets.nodes', 'assets/nodes', ['node.agent:read']),
      leaf('assets.topology', 'assets.topology', 'assets/topology', ['cmdb.asset:read']),
      leaf('assets.processes', 'assets.processes', 'assets/processes', ['cmdb.asset:read']),
      leaf('assets.groups', 'assets.groups', 'assets/groups', ['cmdb.asset:read']),
      leaf('assets.models', 'assets.models', 'assets/models', ['cmdb.asset:read']),
    ],
  },
  {
    key: 'config',
    backendKey: 'config',
    label: N.config,
    icon: SlidersHorizontal,
    scope: 'env',
    children: [
      leaf('config.items', 'config.items', 'config/items', ['config.item:read']),
      leaf('config.files', 'config.files', 'config/files', ['config.file:read']),
      leaf('config.manifests', 'config.manifests', 'config/manifests', ['config.file:read']),
      leaf('config.certificates', 'config.certificates', 'config/certificates', [
        'config.item:read',
      ]),
      leaf('config.masterdata', 'config.masterdata', 'config/master-data', ['config.item:read']),
      leaf('config.dictionary', 'config.dictionaries', 'config/dictionary', ['config.item:read']),
    ],
  },
  {
    key: 'ops',
    backendKey: 'ops',
    label: N.ops,
    icon: SquareTerminal,
    scope: 'env',
    children: [
      leaf('ops.dispatch', 'ops.dispatch', 'ops/dispatch', ['ops.dispatch:execute']),
      leaf('ops.collect', 'ops.collect', 'ops/collect', ['ops.collect:execute']),
      leaf('ops.commands', 'ops.command', 'ops/commands', ['ops.command:execute']),
      leaf('ops.runs', 'ops.records', 'ops/runs', ['ops.record:read']),
      leaf('ops.scripts', 'ops.scripts', 'ops/scripts', ['ops.record:read']),
      leaf('ops.packages', 'ops.software', 'ops/packages', ['ops.record:read']),
      leaf('ops.accounts', 'ops.accounts', 'ops/accounts', ['ops.record:read']),
    ],
  },
  {
    key: 'api',
    backendKey: 'gateway',
    label: N.api,
    icon: Link,
    scope: 'env',
    children: [
      leaf('api.apis', 'gateway.apis', 'api/apis', ['gateway.rule:read']),
      leaf('api.routes', 'gateway.routes', 'api/routes', ['gateway.rule:read']),
      leaf('api.upstreams', 'gateway.upstreams', 'api/upstreams', ['gateway.rule:read']),
      leaf('api.calls', 'gateway.calls', 'api/calls', ['gateway.call:read']),
    ],
  },
  {
    key: 'monitor',
    backendKey: 'observe',
    label: N.monitor,
    icon: Activity,
    scope: 'env',
    children: [
      leaf('monitor.alerts', 'observe.alerts', 'monitor/alerts', ['observe.metric:read']),
      leaf('monitor.metrics', 'observe.metrics', 'monitor/metrics', ['observe.metric:read']),
      leaf('monitor.checks', 'observe.checks', 'monitor/checks', ['observe.metric:read']),
    ],
  },
  {
    key: 'audit',
    backendKey: 'audit',
    label: N.audit,
    icon: ShieldCheck,
    scope: 'env',
    path: 'audit',
    perms: ['audit.log:read'],
    aliases: A.audit,
  },
  {
    key: 'admin',
    backendKey: 'system',
    label: N.admin,
    icon: Settings,
    scope: 'platform',
    children: [
      leaf('admin.environments', 'system.environments', 'environments', [
        'system.environment:read',
      ]),
      leaf('admin.users', 'system.users', 'users', ['system.user:read']),
      leaf('admin.tokens', 'system.tokens', 'tokens', ['system.user:read']),
      leaf('admin.navigation', 'system.menus', 'navigation', ['system.menu:write']),
      leaf('admin.integrations', 'system.integrations', 'integrations', [
        'system.integration:read',
      ]),
      leaf('admin.operationLog', 'system.oplogs', 'operation-log', ['system.oplog:read']),
      leaf('admin.upgrade', 'system.upgrade', 'upgrade', ['system.upgrade:execute']),
    ],
  },
]

export const ENV_BASE = (env: string) => `/console/env/${encodeURIComponent(env)}`
export const ADMIN_BASE = '/console/admin'

/** 一个导航项的完整地址。 */
export function navHref(group: NavGroup, item: NavLeaf | null, env: string | undefined): string {
  if (group.scope === 'platform') return item ? `${ADMIN_BASE}/${item.path}` : ADMIN_BASE
  const base = ENV_BASE(env ?? '')
  if (item) return `${base}/${item.path}`
  return `${base}/${group.path ?? ''}`
}

/** 所有可以打开的页面（一级页面加二级菜单），搜索面板和路由校验用。 */
export interface NavPage {
  group: NavGroup
  item: NavLeaf | null
  key: string
  label: string
  aliases: string[]
  perms: string[]
}

export function allPages(): NavPage[] {
  const out: NavPage[] = []
  for (const g of NAV) {
    if (g.children) {
      for (const c of g.children)
        out.push({
          group: g,
          item: c,
          key: c.key,
          label: c.label,
          aliases: c.aliases,
          perms: c.perms,
        })
    } else {
      out.push({
        group: g,
        item: null,
        key: g.key,
        label: g.label,
        aliases: g.aliases ?? [],
        perms: g.perms ?? [],
      })
    }
  }
  return out
}

/** 由当前路径找到所在的导航项（侧栏高亮、面包屑用）。 */
export function findNav(pathname: string): { group: NavGroup; item: NavLeaf | null } | null {
  const envMatch = pathname.match(/^\/console\/env\/[^/]+\/(.*)$/)
  const adminMatch = pathname.match(/^\/console\/admin\/?(.*)$/)
  const rest = envMatch ? envMatch[1] : adminMatch ? adminMatch[1] : null
  if (rest === null) return null
  const scope: NavScope = envMatch ? 'env' : 'platform'
  let best: { group: NavGroup; item: NavLeaf | null; len: number } | null = null
  for (const g of NAV) {
    if (g.scope !== scope) continue
    if (g.path && (rest === g.path || rest.startsWith(`${g.path}/`))) {
      if (!best || g.path.length > best.len) best = { group: g, item: null, len: g.path.length }
    }
    for (const c of g.children ?? []) {
      if (rest === c.path || rest.startsWith(`${c.path}/`)) {
        if (!best || c.path.length > best.len) best = { group: g, item: c, len: c.path.length }
      }
    }
  }
  return best ? { group: best.group, item: best.item } : null
}

// 页签依附于可见菜单，创建动作还要具备打开实际表单所需的权限。
export const shortcuts = [
  {
    parent: 'apps.templates',
    label: msg.apps.templates.add,
    path: 'apps/templates/new',
    required: ['deploy.template:write'],
  },
  {
    parent: 'apps.records',
    label: msg.apps.stacks.create,
    path: 'apps/records/new',
    required: ['deploy.template:read', 'deploy.stack:execute'],
  },
  {
    parent: 'delivery.projects',
    label: msg.delivery.list.newProject,
    path: 'delivery/projects/new',
    required: ['delivery.project:write'],
  },
  {
    parent: 'apps.records',
    label: msg.release.releases.create,
    path: 'apps/records?publish=1',
    required: quickReleasePermissions,
  },
  ...Object.entries(deploymentSections).flatMap(([group, tabs]) =>
    tabs.slice(1).map((t) => ({
      parent: 'apps.' + group,
      label: t.label,
      path: t.path,
      required: [],
    })),
  ),
]
