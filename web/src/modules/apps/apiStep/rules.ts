import type { StepTypeDescriptor } from '../api'
import L from './messages.json'

export const SEND = 'sendAPI'
const declared: Record<string, string> = {
  execMachine: 'string',
  apiUrl: 'string',
  apiType: 'string',
  ruleId: 'string',
  authType: 'string',
  header: 'headers',
  receiveParams: 'params',
  bodyFormat: 'string',
  bodyFields: 'bodyFields',
  body: 'string',
  timeoutSeconds: 'integer',
  successCode: 'string',
  successTexts: 'stringList',
}

export function apiRegistered(t?: StepTypeDescriptor) {
  const fields = t?.inputFields
  return (
    t?.type === SEND &&
    t.available === true &&
    !t.unavailableReason &&
    !t.deprecated &&
    t.targetsHosts === false &&
    Array.isArray(fields) &&
    fields.length === Object.keys(declared).length &&
    new Set(fields.map((f) => f?.key)).size === fields.length &&
    fields.every(
      (f) =>
        !!f &&
        Object.hasOwn(declared, f.key) &&
        f.type === declared[f.key] &&
        !f.unavailableReason &&
        (f.key === 'apiUrl' || f.key === 'apiType') === f.required,
    )
  )
}

export const authLabels: Record<string, string> = {
  none: L.none,
  bearer: L.bearer,
  basic: L.basic,
  hmac_sha256: L.hmac_sha256,
}
export const bytes = (v: string) => new TextEncoder().encode(v).length
export const control = (v: string) => /\p{Cc}/u.test(v)
export const secret = (v: string) =>
  /(?:postgres(?:ql)?|mysql|mongodb|redis):\/\/|-----BEGIN [A-Z ]*PRIVATE KEY-----|\b(?:bearer|basic)\s+[\w.~+/=-]{8,}/i.test(
    v,
  )

export function sensitiveKey(k: string) {
  const words = k
    .replace(/([a-z0-9])([A-Z])/g, '$1 $2')
    .replace(/([A-Z])([A-Z][a-z])/g, '$1 $2')
    .toLowerCase()
    .split(/[^a-z0-9]+/)
  const key = words.join('')
  return (
    words.some((w) =>
      /^(password|passwd|pwd|passphrase|secret|token|authorization|cookie|credentials?|creds|dsn|kubeconfig)$/.test(
        w,
      ),
    ) ||
    /^(auth|bearer|basicauth|username)$/.test(key) ||
    /password|passwd|passphrase|privatekey|accesskey|secretkey|apikey|signingsecret|connectionurl|databaseurl|jdbcurl/.test(
      key,
    )
  )
}

const managed = new Set([
  'x-hiops-signature',
  'x-hiops-date',
  'host',
  'content-length',
  'transfer-encoding',
  'connection',
  'proxy-connection',
  'te',
  'upgrade',
  'idempotency-key',
  'x-idempotency-key',
  'trailer',
  'expect',
  'accept-encoding',
  'forwarded',
  'x-forwarded-host',
  'x-original-url',
  'x-rewrite-url',
  'x-http-method-override',
  'x-method-override',
])
export const managedHeader = (k: string) => managed.has(k.trim().toLowerCase())

export function protectedUrl(raw: string) {
  if (/^[^/?#]*:\/\/[^/?#]*@/.test(raw) || secret(raw)) return true
  const parts = raw.split('?').slice(1).join('?')
  for (const [key, value] of new URLSearchParams(parts))
    if (sensitiveKey(key) || secret(value)) return true
  return false
}

// 只做离线匹配，不探测地址。实际出站策略及解析后的地址由服务端核验。
function target(raw: string, prefix: boolean) {
  if (
    !raw ||
    raw !== raw.trim() ||
    bytes(raw) > 4096 ||
    control(raw) ||
    /[#\\]/.test(raw) ||
    protectedUrl(raw)
  )
    return
  const parts = /^https:\/\/([^/?#]+)([^?#]*)(\?.*)?$/i.exec(raw)
  if (!parts || /[%@$\s]/.test(parts[1]) || (prefix && (parts[3] || raw.includes('${')))) return
  let host: string, path: string, origin: string
  try {
    const url = new URL(raw)
    origin = url.origin
    host = url.hostname.toLowerCase().replace(/\.+$/, '')
    if (!host || url.port === '0' || parts[1].endsWith(':') || /%2f|%5c/i.test(parts[2])) return
    path = decodeURIComponent(parts[2])
    if (parts[3]) decodeURIComponent(parts[3])
  } catch {
    return
  }
  if (
    ['localhost', 'localhost.localdomain', 'metadata.google.internal', 'metadata.goog'].includes(
      host,
    ) ||
    host.endsWith('.localhost') ||
    /^(127\.|0\.|169\.254\.|(?:22[4-9]|23\d)\.)/.test(host) ||
    ['100.100.100.200', '255.255.255.255', '[::]', '[::1]', '[fd00:ec2::254]'].includes(host) ||
    /^\[(?:fe[89ab]|ff|::ffff:)/.test(host)
  )
    return
  if (/^\d+\.\d+\.\d+\.\d+$/.test(host) && parts[1].split(':')[0] !== host) return
  if (
    control(path) ||
    path.includes('%') ||
    path.includes('//') ||
    path.split('/').some((p) => p === '..' || p === '.')
  )
    return
  const seen = new Set<string>()
  if (parts[3]?.includes(';')) return
  for (const [key, value] of new URLSearchParams(parts[3] ?? '')) {
    if (!key || seen.has(key) || key.includes('${') || control(key + value)) return
    seen.add(key)
  }
  const offset = parts[2].indexOf('${')
  return {
    origin,
    path: prefix ? path.replace(/\/+$/, '') : offset < 0 ? path : parts[2].slice(0, offset),
    templatedPath: offset >= 0,
  }
}

// /api/v1/environments/{project}/api-call-rules 在现有声明中没有响应类型。只接收匹配需要的元数据。
export interface APICallRule {
  id: string
  appId: string
  name: string
  httpsPrefix: string
  authType: string
  hasCredentials: boolean
}
export type Rule = Pick<APICallRule, 'id' | 'name' | 'httpsPrefix' | 'authType'> & {
  origin: string
  path: string
  usable: boolean
}
const order = (a: string, b: string) => (a < b ? -1 : a > b ? 1 : 0)

// 不向查询缓存转存凭据或整个响应。不可用的更长前缀仍参与匹配，避免退回宽泛规则。
export function scopedRules(items: APICallRule[], appId: string) {
  const list: Rule[] = []
  for (const item of items) {
    if (!appId || item?.appId !== appId || typeof item.httpsPrefix !== 'string') continue
    const loc = target(item.httpsPrefix, true)
    if (!loc) continue
    const { id, name, authType, hasCredentials } = item
    const usable =
      [id, name, authType].every(
        (s) => typeof s === 'string' && !!s.trim() && !control(s) && !secret(s),
      ) &&
      Object.hasOwn(authLabels, authType) &&
      hasCredentials === (authType !== 'none') &&
      !('disabled' in item && item.disabled) &&
      !('available' in item && item.available !== true) &&
      !('disabledReason' in item && item.disabledReason) &&
      !('unavailableReason' in item && item.unavailableReason) &&
      !Object.keys(item).some((k) => k !== 'hasCredentials' && sensitiveKey(k))
    list.push({
      ...loc,
      id: usable ? id : '',
      name: usable ? name : '',
      authType: usable ? authType : '',
      httpsPrefix: item.httpsPrefix,
      usable,
    })
  }
  list.sort((a, b) => b.path.length - a.path.length || order(a.name, b.name) || order(a.id, b.id))
  const seen = new Set<string>()
  return list.filter((r) => {
    const key = r.origin + r.path
    if (seen.has(key)) return false
    seen.add(key)
    return true
  })
}

export function matchRule(rules: Rule[], address: string) {
  const loc = target(address, false)
  if (!loc) return { error: address ? L.urlInvalid : L.urlRequired }
  const match = rules.find(
    (r) =>
      loc.origin === r.origin &&
      (!r.path || (!loc.templatedPath && loc.path === r.path) || loc.path.startsWith(r.path + '/')),
  )
  if (!match) return { error: L.noRule }
  if (!match.usable) return { error: L.missingCred }
  return { rule: match }
}
