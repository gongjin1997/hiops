// 资产管理的查询键。主机列表的键是单台主机、使用登记的前缀：主机一变，这几处一起刷新。
import { groupListKey, hostListKey } from '@/lib/query/hosts'

export const assetKeys = {
  /** 资产管理的全部查询。一台主机变了，拓扑计数、动态分组命中、进程和节点都可能跟着变 */
  all: (env: string) => [env, 'assets'] as const,
  hosts: hostListKey,
  host: (env: string, id: string) => [env, 'assets', 'hosts', id] as const,
  hostRequests: (env: string, id: string) => [env, 'assets', 'hosts', id, 'requests'] as const,
  history: (env: string, id: string) => [env, 'assets', 'history', id] as const,
  topology: (env: string) => [env, 'assets', 'topology'] as const,
  masterData: (env: string) => [env, 'assets', 'master-data'] as const,
  regionRules: (env: string) => [env, 'assets', 'region-rules'] as const,
  processes: (env: string) => [env, 'assets', 'processes'] as const,
  groups: groupListKey,
  models: (env: string) => [env, 'assets', 'models'] as const,
  nodes: (env: string) => [env, 'assets', 'nodes'] as const,
  enrollments: (env: string) => [env, 'assets', 'enrollments'] as const,
  agentBuilds: (env: string) => [env, 'assets', 'agent-builds'] as const,
  saltMasters: (env: string) => [env, 'assets', 'salt', 'masters'] as const,
  saltBindings: (env: string) => [env, 'assets', 'salt', 'bindings'] as const,
  saltFiles: (env: string) => [env, 'assets', 'salt', 'files'] as const,
  hostServices: (env: string) => [env, 'assets', 'host-services'] as const,
  managedFiles: (env: string, node: string) =>
    [env, 'assets', 'nodes', node, 'managed-files'] as const,
  nodeRuntime: (env: string, node: string) => [env, 'assets', 'nodes', node, 'runtime'] as const,
  nodeMaintenance: (env: string, node: string) =>
    [env, 'assets', 'nodes', node, 'maintenance'] as const,
  peerPermits: (env: string, node: string) =>
    [env, 'assets', 'nodes', node, 'peer-permits'] as const,
  peerProbe: (env: string, id: string) => [env, 'assets', 'peer-probes', id] as const,
  nodeLifecycle: (env: string, node: string) =>
    [env, 'assets', 'nodes', node, 'lifecycle'] as const,
  hostRuns: (env: string, host: string) => [env, 'assets', 'host-runs', host] as const,
}
