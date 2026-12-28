import type { CheckConfig as WireConfig } from '@/api/schema'
import type { CheckDefinition, CheckInput } from '../api'
import L from './messages.json'

export interface CheckFormValues {
  name: string
  checkType: 'http' | 'tcp' | 'process' | 'script'
  executor: 'platform' | 'node'
  status: string
  targetHosts?: string[]
  url?: string
  method?: string
  expectStatusMin?: number
  expectStatusMax?: number
  expectBodyContains?: string
  host?: string
  port?: number
  processName?: string
  processPattern?: string
  minInstances?: number
  scriptId?: string
  executeUser?: string
  periodSeconds: number
  attempts: number
  intervalSeconds: number
  timeoutSeconds: number
  alertAfterFailures: number
  passThresholdPercent: number
}

export const configFields = {
  http: ['method', 'url', 'expectStatusMin', 'expectStatusMax', 'expectBodyContains'],
  tcp: ['host', 'port'],
  process: ['processName', 'processPattern', 'minInstances'],
  script: ['scriptId', 'executeUser'],
} as const
export type CheckKind = keyof typeof configFields

export function initialCheck(item?: CheckDefinition): CheckFormValues {
  return {
    name: item?.name ?? '',
    checkType: (item?.checkType as CheckFormValues['checkType']) ?? 'http',
    executor: (item?.executor as CheckFormValues['executor']) ?? 'platform',
    status: item?.status ?? 'active',
    targetHosts: Array.isArray(item?.config?.targetHosts)
      ? item.config.targetHosts.filter((h) => typeof h === 'string')
      : [],
    url: item?.config?.url ?? '',
    method: item?.config?.method ?? 'GET',
    expectStatusMin: item?.config?.expectStatusMin ?? 200,
    expectStatusMax: item?.config?.expectStatusMax ?? (item?.config?.expectStatusMin || 399),
    expectBodyContains: item?.config?.expectBodyContains ?? '',
    host: item?.config?.host ?? '',
    port: item?.config?.port ?? (item?.checkType === 'tcp' ? undefined : 80),
    processName: item?.config?.processName ?? '',
    processPattern: item?.config?.processPattern ?? '',
    minInstances: item?.config?.minInstances ?? 1,
    scriptId: item?.config?.scriptId ?? '',
    executeUser: item?.config?.executeUser ?? '',
    periodSeconds: item?.periodSeconds ?? 60,
    attempts: item?.attempts ?? 1,
    intervalSeconds: item?.intervalSeconds ?? 5,
    timeoutSeconds: item?.timeoutSeconds ?? 10,
    alertAfterFailures: item?.alertAfterFailures ?? 3,
    passThresholdPercent: item?.passThresholdPercent ?? 100,
  }
}

function stringMap(value: unknown): value is Record<string, string> {
  return (
    !!value &&
    typeof value === 'object' &&
    !Array.isArray(value) &&
    Object.values(value).every((v) => typeof v === 'string')
  )
}

// The shared list type models only the editable subset. PUT replaces the full config.
type StoredConfig = Omit<WireConfig, 'method'> & { method?: string }
type Result = { body: CheckInput; error?: never } | { error: string; body?: never }

export function checkRequest(v: CheckFormValues, item?: CheckDefinition): Result {
  if (!Object.hasOwn(configFields, v.checkType)) return { error: L.badType }
  const old = (item?.config ?? {}) as StoredConfig
  if (
    (old.headers !== undefined && !stringMap(old.headers)) ||
    (old.scriptArgs !== undefined && !stringMap(old.scriptArgs))
  )
    return { error: L.invalidMap }
  if (
    old.targetHosts !== undefined &&
    (!Array.isArray(old.targetHosts) || old.targetHosts.some((h) => typeof h !== 'string'))
  )
    return { error: L.invalidTargets }

  const executor = v.checkType === 'process' || v.checkType === 'script' ? 'node' : v.executor
  const same = item?.checkType === v.checkType
  // Never transfer request headers or script arguments to a different type.
  const config: StoredConfig = same
    ? { ...old }
    : executor === 'node' && old.targetHosts
      ? { targetHosts: old.targetHosts }
      : {}
  if (same && v.checkType === 'script' && v.scriptId !== (old.scriptId ?? '')) {
    delete config.scriptArgs
    delete config.expectExitCode
  }
  if (executor === 'node' && v.targetHosts !== undefined) {
    if (
      !Array.isArray(v.targetHosts) ||
      v.targetHosts.some((h) => typeof h !== 'string' || !h.trim() || h.includes('\0'))
    ) {
      return { error: L.invalidTargets }
    }
    const targets = [...new Set(v.targetHosts.map((h) => h.trim()))]
    if (targets.length) config.targetHosts = targets
    else delete config.targetHosts
  }
  if (executor !== 'node' && item?.executor === 'node') delete config.targetHosts
  const initial = initialCheck(item)
  for (const key of configFields[v.checkType]) {
    if (same && v[key] === initial[key]) continue
    const value = v[key]
    if (value == null || value === '') delete config[key]
    else {
      const next = typeof value === 'string' && key !== 'expectBodyContains' ? value.trim() : value
      Object.assign(config, { [key]: next })
    }
  }
  return {
    body: {
      scopeType: item?.scopeType ?? 'periodic',
      scopeId: item?.scopeId,
      stage: item?.stage,
      name: v.name.trim(),
      checkType: v.checkType,
      executor,
      status: v.status || 'active',
      config,
      startupDelaySeconds: item?.startupDelaySeconds ?? 0,
      attempts: v.attempts ?? 1,
      intervalSeconds: v.intervalSeconds ?? 5,
      timeoutSeconds: v.timeoutSeconds ?? 10,
      passThresholdPercent: v.passThresholdPercent ?? 100,
      periodSeconds: v.periodSeconds ?? 60,
      alertAfterFailures: v.alertAfterFailures ?? 3,
    },
  }
}
