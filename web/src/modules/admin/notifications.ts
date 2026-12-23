// 平台通知只在管理、发送、回执和业务候选路由都已注册时读取。
// 旧版的 integrations.notify 由审批汇总产生，不能用来判断是否开放。
import { api, enc, newIdempotencyKey } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import { msg } from '@/i18n'
import type { RuntimeSettings } from './api'
import { notify as N } from './integrationMessages.json'
import F from './notificationMessages.json'

const channels = '/system/notification-channels'
const tests = '/system/notification-tests'
const uses = ['alert', 'task'] as const
export type Purpose = (typeof uses)[number]

const methods = ['webhook', 'wecom', 'dingtalk', 'feishu', 'smtp'] as const
export type ChannelKind = (typeof methods)[number]
export type SmtpTlsMode = 'starttls' | 'tls' | 'none'
const tlsModes: readonly SmtpTlsMode[] = ['starttls', 'tls', 'none']
export const robotHosts = {
  wecom: 'qyapi.weixin.qq.com',
  dingtalk: 'oapi.dingtalk.com',
  feishu: 'open.feishu.cn',
}

export interface TestResult {
  deniedByPolicy?: boolean
  retry?: 'scheduled' | 'exhausted'
  httpStatus?: string
  smtpCode?: string
  providerCode?: string
  testId: string
  channelId: string
  revision: number
  status: 'pending' | 'succeeded' | 'failed' | 'unknown'
  requestId: string
  createdAt: string
  finishedAt?: string | null
}

export interface Channel {
  id: string
  revision: number
  name: string
  kind: ChannelKind
  enabled: boolean
  purposes: Purpose[]
  urlHost: string
  hasUrl: boolean
  hasSigningSecret: boolean
  smtpHost?: string
  smtpPort?: number
  smtpTlsMode?: SmtpTlsMode
  smtpFrom?: string
  smtpTo?: string[]
  smtpUsername?: string
  hasSmtpPassword?: boolean
  lastTest: TestResult | null
  updatedAt: string
}

export interface ChannelList {
  kinds?: ChannelKind[]
  purposes: Purpose[]
  items: Channel[]
}

interface ChannelResponse {
  capabilities?: { kinds?: string[]; purposes?: string[] }
  items: Channel[]
  total: number
}

export interface Draft {
  kind?: ChannelKind
  name: string
  enabled: boolean
  purposes: Purpose[]
  url?: string
  signingSecret?: string
  clearSigningSecret?: boolean
  smtpHost?: string
  smtpPort?: number
  smtpTlsMode?: SmtpTlsMode
  smtpFrom?: string
  smtpToText?: string
  smtpUsername?: string
  smtpPassword?: string
  clearSmtpPassword?: boolean
}

type Paths = Record<string, Record<string, unknown>>
export function registered(paths?: Paths) {
  if (!paths) return false
  const routes = new Map(
    Object.entries(paths).map(([path, ops]) => [path.replace(/\{[^/{}]+\}/g, '{}'), ops]),
  )
  return !!(
    routes.get(channels)?.get &&
    routes.get(channels)?.post &&
    routes.get(channels + '/{}')?.put &&
    routes.get(channels + '/{}/test')?.post &&
    routes.get(tests + '/{}')?.get &&
    routes.get('/environments/{}/notification-options')?.get
  )
}

// 原通用列表可没有 kinds。新服务以本次 capabilities.kinds 为准，不从渠道名称或主机猜类型。
export const availableKinds = (list: ChannelList): ChannelKind[] => list.kinds ?? ['webhook']

export function requestNumber(value: unknown) {
  return typeof value === 'string' &&
    /^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$/.test(value) &&
    !/^(?:hiops_(?:pat|sa)_|eyJ[^.]*\.)/i.test(value)
    ? value
    : ''
}

export function errorNumber(error: unknown) {
  return isApiError(error) ? requestNumber(error.details.requestId ?? error.body.requestId) : ''
}

// 不缓存接口的自由文本 message，也不把服务端可能附带的连接参数传给界面。
export function receipt(
  result: (TestResult & { message?: unknown }) | null,
  channel: Channel,
  testId?: string,
): TestResult | null {
  if (
    !result ||
    result.channelId !== channel.id ||
    result.revision !== channel.revision ||
    !result.testId ||
    (testId && testId !== result.testId)
  )
    return null
  const { status, createdAt, finishedAt } = result
  // 重试由服务端调度，页面只识别回执中的固定摘要，不复制原文或自行重发。
  const message =
    (status === 'failed' || status === 'pending') && typeof result.message === 'string'
      ? result.message
      : ''
  const retry: TestResult['retry'] =
    status === 'pending' && message.endsWith(F.scheduled)
      ? 'scheduled'
      : status === 'failed' && message.endsWith(F.exhausted)
        ? 'exhausted'
        : undefined
  const denied =
    message.includes(F.policyMarker) && F.deniedMarkers.some((text) => message.includes(text))
  const http = channel.kind === 'smtp' ? undefined : /\bHTTP\s+([1-5]\d{2})\b/i.exec(message)?.[1]
  const smtp = channel.kind === 'smtp' ? /\bSMTP\s+([2-5]\d{2})\b/i.exec(message)?.[1] : undefined
  const code =
    channel.kind === 'webhook' || channel.kind === 'smtp'
      ? undefined
      : /(?:错误码|返回码|\berrcode|\bcode)\s*[:：=]?\s*(-?\d{1,10})(?!\d)/i.exec(message)?.[1]
  return {
    testId: result.testId,
    channelId: channel.id,
    revision: channel.revision,
    status: ['succeeded', 'failed', 'pending'].includes(status) ? status : 'unknown',
    requestId: requestNumber(result.requestId),
    createdAt,
    finishedAt,
    ...(retry && { retry }),
    ...(denied && { deniedByPolicy: true }),
    ...(http && { httpStatus: http }),
    ...(smtp && { smtpCode: smtp }),
    ...(code && { providerCode: code }),
  }
}

export function testSummary(item: Channel, result: TestResult) {
  if (result.status === 'succeeded') return N.received
  if (result.status === 'unknown' || (result.status === 'pending' && !result.retry))
    return N.unknown
  if (result.deniedByPolicy) {
    const host =
      item.kind === 'webhook' || item.kind === 'smtp' ? item.urlHost : robotHosts[item.kind]
    return host ? F.policy + ' ' + host : F.invalidPolicy
  }
  const code = result.providerCode
    ? F.code + ' ' + result.providerCode
    : result.smtpCode
      ? F.smtp + ' ' + result.smtpCode
      : result.httpStatus
        ? F.http + ' ' + result.httpStatus
        : undefined
  if (result.retry) return (code ?? F.throttled) + F.retrySeparator + F[result.retry]
  if (code) return code
  if (item.kind === 'smtp') return F.smtpFailure
  return item.kind === 'webhook' ? N.failedHint : F.robotFailure
}

export function validEmail(value: string) {
  const s = value.trim()
  if (!s || s.length > 254 || /[\s<>",;\\]/.test(s)) return false
  const at = s.lastIndexOf('@')
  if (at <= 0 || at === s.length - 1 || s.indexOf('@') !== at) return false
  const local = s.slice(0, at)
  const domain = s.slice(at + 1).toLowerCase()
  if (
    local.length > 64 ||
    domain.length > 253 ||
    domain.startsWith('.') ||
    domain.endsWith('.') ||
    domain.includes('..')
  )
    return false
  return domain.split('.').every((label) => /^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$/.test(label))
}

export function validSmtpHost(value: string) {
  const s = value.trim()
  if (!s || s.length > 253 || /[\s/\\@#?"']/.test(s)) return false
  if (/^\d{1,3}(?:\.\d{1,3}){3}$/.test(s)) {
    return s.split('.').every((part) => Number(part) >= 0 && Number(part) <= 255)
  }
  if (s.includes(':')) return /^\[?[0-9a-fA-F:]+\]?$/.test(s)
  const lower = s.toLowerCase()
  if (lower.startsWith('.') || lower.endsWith('.') || lower.includes('..')) return false
  return lower.split('.').every((label) => /^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$/.test(label))
}

export function parseSmtpRecipients(raw?: string) {
  if (!raw) return []
  const items = raw
    .split(/[\n,;，；]+/)
    .map((s) => s.trim())
    .filter(Boolean)
  const seen = new Set<string>()
  const out: string[] = []
  for (const item of items) {
    const key = item.toLowerCase()
    if (!seen.has(key)) {
      seen.add(key)
      out.push(item)
    }
  }
  return out
}

export function readChannels(response: ChannelResponse): ChannelList | null {
  const caps = response?.capabilities
  const purposes = uses.filter((p) => Array.isArray(caps?.purposes) && caps.purposes.includes(p))
  if (!Array.isArray(caps?.kinds) || !purposes.length) return null
  const kinds = methods.filter((k) => caps.kinds?.includes(k))
  if (!kinds.length) return null
  if (!Array.isArray(response.items)) throw new Error(N.unavailable)
  const items = response.items
    .filter((item) => kinds.includes(item.kind))
    .map((item): Channel => {
      const { id, revision, name, enabled, hasUrl, hasSigningSecret, updatedAt } = item
      if (!id || !Number.isSafeInteger(revision) || revision < 1 || !name || /:\/\//.test(name))
        throw new Error(N.unavailable)
      const smtpMeta =
        item.kind === 'smtp'
          ? {
              ...(typeof item.smtpHost === 'string' &&
                validSmtpHost(item.smtpHost) && { smtpHost: item.smtpHost.trim() }),
              ...(typeof item.smtpPort === 'number' &&
                Number.isSafeInteger(item.smtpPort) &&
                item.smtpPort >= 1 &&
                item.smtpPort <= 65535 && { smtpPort: item.smtpPort }),
              ...(tlsModes.includes(item.smtpTlsMode as SmtpTlsMode) && {
                smtpTlsMode: item.smtpTlsMode,
              }),
              ...(typeof item.smtpFrom === 'string' &&
                validEmail(item.smtpFrom) && { smtpFrom: item.smtpFrom.trim() }),
              ...(Array.isArray(item.smtpTo) && {
                smtpTo: item.smtpTo.filter(
                  (x): x is string => typeof x === 'string' && validEmail(x),
                ),
              }),
              ...(typeof item.smtpUsername === 'string' &&
                item.smtpUsername.trim() && { smtpUsername: item.smtpUsername.trim() }),
              ...(item.hasSmtpPassword === true && { hasSmtpPassword: true }),
            }
          : {}
      return {
        id,
        revision,
        name,
        kind: item.kind,
        enabled,
        hasUrl,
        hasSigningSecret: item.kind !== 'wecom' && item.kind !== 'smtp' && hasSigningSecret,
        ...smtpMeta,
        updatedAt,
        purposes: purposes.filter((p) => item.purposes?.includes(p)),
        urlHost:
          hasUrl && typeof item.urlHost === 'string' && /^[\w.:[\]-]+$/.test(item.urlHost)
            ? item.urlHost
            : '',
        lastTest: enabled ? receipt(item.lastTest, item) : null,
      }
    })
  return { purposes, items, ...((kinds.length > 1 || kinds[0] !== 'webhook') && { kinds }) }
}

export function validAddress(value: string, kind: ChannelKind = 'webhook') {
  if (kind === 'smtp') return false
  if (!/^https:\/\/[^/\s]/i.test(value) || /[\s#\\]/.test(value)) return false
  try {
    const address = new URL(value)
    const authority = value.slice(8).split(/[/?]/, 1)[0].toLowerCase()
    if (!address.hostname || address.username || address.password || authority.includes('@'))
      return false
    if (kind === 'webhook') return true
    const host = robotHosts[kind]
    return address.host === host && (authority === host || authority === host + ':443')
  } catch {
    return false
  }
}

function hostMatches(channel: Channel) {
  if (channel.kind === 'webhook' || channel.kind === 'smtp') return true
  return channel.urlHost.toLowerCase().replace(/:443$/, '') === robotHosts[channel.kind]
}

function smtpInputProvided(draft: Draft) {
  return !!(
    draft.smtpHost?.trim() ||
    draft.smtpPort ||
    draft.smtpTlsMode ||
    draft.smtpFrom?.trim() ||
    draft.smtpToText?.trim() ||
    draft.smtpUsername?.trim() ||
    draft.smtpPassword?.trim() ||
    draft.clearSmtpPassword
  )
}

export function draftErrors(draft: Draft, list: ChannelList, original?: Channel) {
  const errors: Partial<Record<keyof Draft, string>> = {}
  const kind = original?.kind ?? draft.kind ?? availableKinds(list)[0]
  if (
    !availableKinds(list).includes(kind) ||
    (original && draft.kind && draft.kind !== original.kind)
  )
    errors.kind = F.choose
  if (!draft.enabled && original?.enabled) return errors
  const name = draft.name.trim()
  if (!name || Array.from(name).length > 128 || /:\/\//.test(name)) errors.name = N.nameInvalid
  else if (
    list.items.some(
      (c) => c.id !== original?.id && c.name.trim().toLowerCase() === name.toLowerCase(),
    )
  )
    errors.name = N.duplicate
  if (!draft.enabled) return errors
  if (!list.purposes.some((p) => draft.purposes?.includes(p))) errors.purposes = N.purposeRequired
  if (kind === 'smtp') {
    if (!smtpInputProvided(draft) && original?.hasUrl) return errors
    const host = (draft.smtpHost ?? original?.smtpHost ?? '').trim()
    const port = draft.smtpPort ?? original?.smtpPort ?? 0
    const from = (draft.smtpFrom ?? original?.smtpFrom ?? '').trim()
    const recipients =
      draft.smtpToText !== undefined
        ? parseSmtpRecipients(draft.smtpToText)
        : (original?.smtpTo ?? [])
    const username = draft.clearSmtpPassword
      ? ''
      : (draft.smtpUsername ?? original?.smtpUsername ?? '').trim()
    const password = draft.smtpPassword?.trim() ?? ''
    if (!validSmtpHost(host)) errors.smtpHost = F.smtpHostInvalid
    if (!Number.isSafeInteger(port) || port < 1 || port > 65535) errors.smtpPort = F.smtpPortInvalid
    if (!validEmail(from)) errors.smtpFrom = F.smtpFromInvalid
    if (!recipients.length || recipients.length > 20 || !recipients.every(validEmail))
      errors.smtpToText = F.smtpToInvalid
    const hostPortChanged =
      !!original?.hasUrl &&
      (host.toLowerCase() !== (original.smtpHost ?? '').toLowerCase() || port !== original.smtpPort)
    const userChanged =
      !!original?.hasUrl && !draft.clearSmtpPassword && username !== (original.smtpUsername ?? '')
    if (draft.clearSmtpPassword && (password || hostPortChanged || draft.smtpUsername?.trim()))
      errors.clearSmtpPassword = N.secretInvalid
    if (password && !username) errors.smtpUsername = F.smtpUsernameRequired
    if ((hostPortChanged || userChanged) && original?.hasSmtpPassword && !password && username)
      errors.smtpPassword = F.smtpPasswordRequired
    else if (
      username &&
      !password &&
      !(original?.hasSmtpPassword && !hostPortChanged && !userChanged && !draft.clearSmtpPassword)
    )
      errors.smtpPassword = F.smtpPasswordNeed
    return errors
  }
  const url = draft.url?.trim()
  if (url ? !validAddress(url, kind) : !original?.hasUrl) {
    errors.url = kind === 'webhook' ? N.addressInvalid : F.domain + ' ' + robotHosts[kind]
  } else if (!url && original && !hostMatches(original)) errors.url = F.hostError
  if (kind !== 'wecom') {
    if (url && original?.hasSigningSecret && !draft.signingSecret?.trim())
      errors.signingSecret = N.secretRequired
    if (draft.clearSigningSecret && (url || draft.signingSecret))
      errors.clearSigningSecret = N.secretInvalid
  }
  return errors
}

export interface ChannelBody {
  name: string
  kind: ChannelKind
  enabled: boolean
  purposes: Purpose[]
  revision?: number
  url?: string
  signingSecret?: string
  clearSigningSecret?: boolean
  smtpHost?: string
  smtpPort?: number
  smtpTlsMode?: SmtpTlsMode
  smtpFrom?: string
  smtpTo?: string[]
  smtpUsername?: string
  smtpPassword?: string
  clearSmtpPassword?: boolean
}

export function channelBody(draft: Draft, list: ChannelList, original?: Channel): ChannelBody {
  const kind = original?.kind ?? draft.kind ?? availableKinds(list)[0]
  if (!availableKinds(list).includes(kind) || (original && draft.kind && draft.kind !== kind))
    throw new Error(F.choose)
  const disable = original?.enabled && !draft.enabled
  const base = {
    name: disable ? original.name : draft.name.trim(),
    kind,
    enabled: draft.enabled,
    purposes: draft.enabled
      ? list.purposes.filter((p) => draft.purposes.includes(p))
      : (original?.purposes ?? []),
    ...(original && { revision: original.revision }),
  }
  if (kind === 'smtp') {
    if (!draft.enabled || (!smtpInputProvided(draft) && original?.hasUrl)) return base
    const smtpHost = draft.smtpHost?.trim()
    const smtpPort = draft.smtpPort
    const smtpTlsMode = draft.smtpTlsMode
    const smtpFrom = draft.smtpFrom?.trim()
    const smtpTo =
      draft.smtpToText !== undefined ? parseSmtpRecipients(draft.smtpToText) : undefined
    const smtpUsername = draft.clearSmtpPassword ? undefined : draft.smtpUsername?.trim()
    const smtpPassword = draft.smtpPassword?.trim()
    return {
      ...base,
      ...(smtpHost && { smtpHost }),
      ...(smtpPort && { smtpPort }),
      ...(smtpTlsMode && { smtpTlsMode }),
      ...(smtpFrom && { smtpFrom }),
      ...(smtpTo?.length && { smtpTo }),
      ...(smtpUsername && { smtpUsername }),
      ...(smtpPassword && { smtpPassword }),
      ...(draft.clearSmtpPassword && { clearSmtpPassword: true }),
    }
  }
  const signed = kind !== 'wecom'
  const url = draft.url?.trim()
  return {
    ...base,
    ...(draft.enabled && url && { url }),
    ...(draft.enabled && signed && draft.signingSecret && { signingSecret: draft.signingSecret }),
    ...(draft.enabled && signed && draft.clearSigningSecret && { clearSigningSecret: true }),
  }
}

export function canTest(item: Channel) {
  return (
    item.enabled && item.hasUrl && !!item.urlHost && hostMatches(item) && item.purposes.length > 0
  )
}

// 只有当汇总和本版回执都通过才显示绿色。单次回执不能盖过其他渠道的失败。
export function summaryStatus(server: string | undefined, items: Channel[], waiting: boolean) {
  if (!server || !Object.hasOwn(msg.admin.common.statusLabels, server)) return
  const active = items.filter((c) => c.enabled)
  if (!active.length) return 'unconfigured'
  if (server === 'test_failed' || active.some((c) => c.lastTest?.status === 'failed'))
    return 'test_failed'
  if (waiting || active.some((c) => c.lastTest?.status !== 'succeeded'))
    return 'configured_untested'
  return server
}

// 同一抽屉内仅保留最近一次提交，关闭即释放。请求正文不进入 Query 缓存或存储。
export function createSaveIntent() {
  let previous: ReturnType<typeof channelBody> | undefined
  let key = ''
  return (body: ReturnType<typeof channelBody>) => {
    if (JSON.stringify(previous) !== JSON.stringify(body)) {
      key = newIdempotencyKey()
      previous = body
    }
    return key
  }
}

// 默认按更新时间降序，单页上限 200。取齐脱敏数据后再判重、核对回执与汇总。
async function listChannels(signal: AbortSignal) {
  const pageSize = 200
  const getPage = (page: number) =>
    api.get<ChannelResponse>(channels, { signal, query: { page, pageSize } })
  const first = await getPage(1)
  const list = readChannels(first)
  if (!list) return null
  const byId = new Map(list.items.map((c) => [c.id, c]))
  for (let page = 2; page <= Math.ceil(first.total / pageSize); page++) {
    const more = readChannels(await getPage(page))
    if (
      !more ||
      availableKinds(more).join() !== availableKinds(list).join() ||
      more.purposes.join() !== list.purposes.join()
    )
      return null
    for (const item of more.items) byId.set(item.id, item)
  }
  return { ...list, items: Array.from(byId.values()) }
}

export const notifications = {
  routes: async () => registered((await api.get<{ paths?: Paths }>('/openapi.json'))?.paths),
  // 只取有无对外地址，缓存中不保留地址及其余运行参数。
  linkState: async (signal: AbortSignal) => {
    try {
      const data = await api.get<Pick<RuntimeSettings, 'externalUrl'>>('/system/settings/runtime', {
        signal,
      })
      if (typeof data?.externalUrl !== 'string') return 'unknown'
      return data.externalUrl.trim() ? 'configured' : 'missing'
    } catch (error) {
      return isApiError(error) && error.status === 403 ? 'denied' : 'unknown'
    }
  },
  list: listChannels,
  save: (id: string | undefined, body: ReturnType<typeof channelBody>, idempotencyKey: string) =>
    id
      ? api.put<Channel>(`${channels}/${enc(id)}`, body, { idempotencyKey })
      : api.post<Channel>(channels, body, { idempotencyKey }),
  send: (item: Channel, idempotencyKey: string, signal: AbortSignal) =>
    api.post<{ testId: string }>(
      `${channels}/${enc(item.id)}/test`,
      { revision: item.revision },
      { idempotencyKey, signal },
    ),
  result: (testId: string, signal: AbortSignal) =>
    api.get<TestResult>(`${tests}/${enc(testId)}`, { signal }),
}
