import type { GatewayRule } from './api'
import M from './gatewayMessages.json'

// 来自网关读取规则时所在的环境事务。不能从接口归属、部署应用、路由参数或名单推导。
export interface CallerBinding {
  envId?: string
  callerAppId?: string
}

export function boundCaller(env: string, data?: CallerBinding) {
  const id = data?.callerAppId
  return data?.envId === env &&
    typeof id === 'string' &&
    id &&
    id === id.trim() &&
    !/[\p{Cc}\p{Cs}]/u.test(id)
    ? id
    : undefined
}

export function callerOptions(caller: string | undefined, existing: string[] = []) {
  const options = caller
    ? [{ value: caller, label: M.callerOption.replace('{id}', () => caller) }]
    : []
  // 既有授权可以原样保留或移除，不替换为环境应用，也不默认勾选。
  for (const value of new Set(existing)) {
    if (value && value !== caller)
      options.push({ value, label: M.historic.replace('{id}', () => value) })
  }
  return options
}

export function callerAccess(
  rule: Pick<GatewayRule, 'appId' | 'authAppIds'>,
  caller: string | undefined,
  ids?: string[],
) {
  if (!caller) return 'unknown'
  if (rule.appId === caller) return 'owner'
  return (ids ? ids.includes(caller) : rule.authAppIds?.some((entry) => entry?.appid === caller))
    ? 'listed'
    : 'denied'
}
