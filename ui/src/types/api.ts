// 接口返回的内容，和 internal/server、internal/core 里的结构一一对应。
export type Role = 'admin' | 'operator' | 'viewer'
export interface User {
  id: number
  username: string
  name: string
  role: Role
  mustChange: boolean
  disabled: boolean
  createdAt: number
}
export interface Settings {
  site: string
  timezone: string
}
export interface Env {
  id: string
  name: string
}
export interface Me {
  user: User
  settings: Settings
  envs: Env[]
  version: string
  addresses: string[]
  importDir: string
}

export interface Facts {
  os: string
  kernel: string
  arch: string
  cpu: number
  memory: number
  disks: { path: string; total: number; free: number }[] | null
  ips: string[] | null
  root: boolean
}
export interface Host {
  id: string
  env: string
  name: string
  ip: string
  facts: Facts
  lastSeen: number
  createdAt: number
  online: boolean
  installs: { id: string; name: string; package: string }[]
}

/** 在一台机器上做过的一次执行，status 只看这台机器 */
export interface HostRun {
  id: string
  installId: string
  name: string
  action: Action
  version: string
  oldVersion: string
  status: RunStatus
  createdBy: string
  createdAt: number
  finishedAt: number | null
}
export interface HostDetail extends Host {
  software: InstallRow[]
  runs: HostRun[]
}

export type ParamType = 'text' | 'textarea' | 'number' | 'port' | 'password' | 'bool' | 'select'
export interface Param {
  name: string
  title: string
  type: ParamType
  default: string | null
  optional: boolean
  help: string
  options: { value: string; title: string }[] | null
  generate: boolean
  from: string
  on: string[] | null
}
export interface HostRole {
  role: string
  title: string
  help: string
  min: number
  max: number
}
export interface Step {
  name: string
  on: string[] | null
  first: boolean
  serial: boolean
  run: string
  http: string
  tcp: string
  timeout: number
}
export interface Spec {
  name: string
  title: string
  version: string
  kind: 'base' | 'product'
  description: string
  requires: { arch: string[] | null; cpu: number; memory: number; disk: number }
  hosts: HostRole[]
  params: Param[] | null
  install: Step[] | null
  upgrade: Step[] | null
  uninstall: Step[] | null
  check: Step[] | null
  outputs: { name: string; title: string; value: string; secret: boolean }[] | null
}
export interface Package {
  name: string
  version: string
  spec: Spec
  files: { path: string; size: number }[]
  size: number
  createdBy: string
  createdAt: number
}
export interface Incoming {
  name: string
  size: number
  at: number
}

export type InstallStatus =
  'running' | 'ok' | 'installed' | 'offline' | 'unhealthy' | 'failed' | 'removed' | 'forgotten'
export type Action = 'install' | 'upgrade' | 'update' | 'rollback' | 'check' | 'uninstall'
export interface InstallRow {
  id: string
  env: string
  name: string
  package: string
  title: string
  kind: 'base' | 'product'
  version: string
  status: InstallStatus
  checkedAt: number | null
  action: Action
  target: string
  latest: string
  hosts: string[]
  address: string
  outdated: boolean
  createdBy: string
  createdAt: number
  updatedAt: number
  removedAt: number | null
}
export type TaskStatus =
  'waiting' | 'pending' | 'running' | 'success' | 'failed' | 'canceled' | 'skipped'
export interface Task {
  id: number
  step: number
  hostId: string
  hostName: string
  hostIp: string
  online: boolean
  role: string
  status: TaskStatus
  attempt: number
  error: string
  busy?: string
  startedAt: number | null
  finishedAt: number | null
}
export type RunStatus = 'running' | 'stopping' | 'success' | 'failed' | 'stopped'
export interface Run {
  id: string
  action: Action
  version: string
  oldVersion: string
  steps: { name: string; kind: string; serial?: boolean; timeout: number }[]
  status: RunStatus
  createdBy: string
  createdAt: number
  finishedAt: number | null
  tasks?: Task[]
}
export interface Output {
  name: string
  title: string
  value: string
  secret: boolean
}
export interface InstallDetail extends InstallRow {
  roles: {
    role: string
    title: string
    hosts: { id: string; name: string; ip: string; online: boolean; deleted: boolean }[]
  }[]
  params: Record<string, string>
  sources: { package: string; title: string; id: string; name: string; changed: string[] }[]
  outputs: Output[]
  usedBy: { id: string; name: string; outdated: boolean }[]
  versions: string[]
  canCheck: boolean
  canUninstall: boolean
  canBack: boolean
  last: string
  run: Run
  runs: Run[]
}
export interface Log {
  text: string
  next: number
  size: number
}
export interface Event {
  id: number
  at: number
  user: string
  action: string
  target: string
  detail: string
}
