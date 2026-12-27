import { bytes, control, protectedUrl, secret, sensitiveKey } from '../../apiStep/rules'
import L from './messages.json'

type Config = Record<string, unknown>
export type Header = { name: string; value: string }
export const methods = ['GET', 'HEAD', 'POST']
const token = /^[!#$%&'*+.^_`|~a-zA-Z0-9-]+$/
const sensitiveName = (key: string) =>
  sensitiveKey(key) || /(?:^|[-_])(?:auth|signature|session(?:id)?|jwt|bearer)(?:[-_]|$)/i.test(key)

export function credential(value: string) {
  return (
    secret(value) ||
    /\b(?:bearer|basic|digest)\s+\S|(?:^|[\s"';,&])(?:password|passwd|token|api[-_]?key|authorization|cookie|secret)["']?\s*[:=]/i.test(
      value,
    )
  )
}

export function headerError(rows: Header[]) {
  if (rows.length > 32) return L.maxHeaders
  const names = new Set<string>()
  for (const { name, value } of rows) {
    if (sensitiveName(name) || credential(value)) return L.sensitive
    if (!token.test(name)) return L.nameError
    if (names.has(name.toLowerCase())) return L.duplicate
    names.add(name.toLowerCase())
    if (control(value) || /\p{Cs}/u.test(value)) return L.invalid
  }
}

export function headers(config: Config): Header[] | undefined {
  const value = config.headers
  if (value === undefined) return []
  if (!value || Array.isArray(value) || typeof value !== 'object') return
  const rows: Header[] = []
  for (const [name, entry] of Object.entries(value)) {
    if (typeof entry !== 'string') return
    rows.push({ name, value: entry })
  }
  if (!headerError(rows)) return rows
}

export function safeAddress(url: string) {
  if (protectedUrl(url) || credential(url)) return false
  try {
    const u = new URL(url)
    if (u.username || u.password) return false
    for (const [key, value] of u.searchParams)
      if (sensitiveName(key) || credential(value)) return false
  } catch {
    /* 编辑中的不完整地址由格式校验提示。 */
  }
  return true
}

export function protectedHttp(config: Config) {
  return (
    !headers(config) ||
    [config.url, config.target].some(
      (v) => v !== undefined && (typeof v !== 'string' || !safeAddress(v)),
    ) ||
    (config.expectBodyContains !== undefined &&
      (typeof config.expectBodyContains !== 'string' || credential(config.expectBodyContains)))
  )
}

function address(value: unknown) {
  if (
    typeof value !== 'string' ||
    bytes(value) > 2048 ||
    !/^https?:\/\/[^/?#]/.test(value) ||
    /[\s\\\p{Cc}\p{Cs}]/u.test(value) ||
    /%(?![a-fA-F0-9]{2})/.test(value) ||
    !safeAddress(value)
  )
    return false
  try {
    return !!new URL(value).hostname
  } catch {
    return false
  }
}

const status = (v: unknown) => typeof v === 'number' && Number.isInteger(v) && v >= 100 && v <= 599
export function httpErrors(config: Config) {
  const {
    method,
    url,
    expectStatusMin: min,
    expectStatusMax: max,
    expectBodyContains: body,
  } = config
  const onlyMax = min === undefined && max !== undefined
  const invalid =
    (min !== undefined && !status(min)) ||
    (max !== undefined && !status(max)) ||
    (typeof min === 'number' && typeof max === 'number' && min > max)
  return {
    method:
      method !== undefined && method !== '' && !methods.includes(String(method))
        ? L.methodError
        : undefined,
    url: !address(url) ? L.urlError : undefined,
    range: onlyMax ? L.onlyMax : invalid ? L.range : undefined,
    body:
      method === 'HEAD' && body
        ? L.conflict
        : typeof body === 'string' && (bytes(body) > 1024 || /[\0\p{Cs}]/u.test(body))
          ? L.bodyError
          : undefined,
  }
}
