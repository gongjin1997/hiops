import type { StackOpsCheck } from '../api'
import L from './messages.json'
import { httpErrors, protectedHttp } from './http/model'
import { problem, protectedScript } from './script/model'
import { scriptSession } from './script/access'

export type Draft = Omit<StackOpsCheck, 'timeoutSeconds'> & {
  timeoutSeconds: number | string
  [scriptSession]?: object
}
export type Errors = Partial<
  Record<'name' | 'timeout' | 'host' | 'port' | 'process' | 'instances' | 'config', string>
>
const keys: Record<string, string[]> = {
  http: ['url', 'method', 'headers', 'expectStatusMin', 'expectStatusMax', 'expectBodyContains'],
  tcp: ['host', 'port'],
  process: ['processName', 'processPattern', 'minInstances'],
  script: [
    'scriptId',
    'scriptName',
    'scriptType',
    'scriptDigest',
    'executeUser',
    'scriptArgs',
    'expectExitCode',
  ],
}

// 不让控件在失焦时舍入或钳制输入。非法数字只出现在本地草稿中。
export function numeric(value: string) {
  return /^\d+$/.test(value) && Number.isSafeInteger(Number(value)) ? Number(value) : value
}
const integer = (value: unknown, max: number) =>
  typeof value === 'number' && Number.isInteger(value) && value >= 1 && value <= max
const object = (value: unknown) => !!value && typeof value === 'object' && !Array.isArray(value)
const validString = (value: unknown) => typeof value === 'string' && !/[\0\p{Cs}]/u.test(value)

export function known(row: Draft) {
  if (
    typeof row.name !== 'string' ||
    typeof row.checkType !== 'string' ||
    !Object.hasOwn(keys, row.checkType) ||
    !object(row.config) ||
    !['string', 'number'].includes(typeof row.timeoutSeconds)
  )
    return false
  const cfg = row.config
  if (row.checkType === 'http' && protectedHttp(cfg)) return false
  if (row.checkType === 'script' && protectedScript(cfg)) return false
  if (
    cfg.targetHosts !== undefined &&
    (!Array.isArray(cfg.targetHosts) || !cfg.targetHosts.every(validString))
  )
    return false
  return keys[row.checkType].every((key) => {
    const value = cfg[key]
    if (value === undefined) return true
    if (key === 'headers' || key === 'scriptArgs')
      return object(value) && Object.values(value as object).every(validString)
    if (['port', 'minInstances', 'expectStatusMin', 'expectStatusMax'].includes(key))
      return typeof value === 'number' || typeof value === 'string'
    if (key === 'expectExitCode') return typeof value === 'number'
    return typeof value === 'string'
  })
}

export function replaceable(row: Draft) {
  return (
    known(row) &&
    Object.keys(row.config).every((k) => keys[row.checkType].includes(k) || k === 'targetHosts')
  )
}

export function switchType(row: Draft, checkType: string): Draft {
  if (checkType === row.checkType || !Object.hasOwn(keys, checkType) || !replaceable(row))
    return row
  const config: Draft['config'] =
    checkType === 'process'
      ? { minInstances: 1 }
      : checkType === 'tcp'
        ? { host: '' }
        : checkType === 'http'
          ? { url: '' }
          : { scriptName: '' }
  if (Object.hasOwn(row.config, 'targetHosts')) config.targetHosts = row.config.targetHosts
  const next = { ...row, checkType, config }
  delete next[scriptSession]
  return next
}

export function errors(row: Draft, rows: Draft[]): Errors {
  const out: Errors = {}
  if (!known(row)) return { config: L.unknown }
  const name = row.name.trim()
  if (!name || !validString(name) || Array.from(name).length > 64) out.name = L.nameError
  else if (rows.filter((v) => typeof v.name === 'string' && v.name.trim() === name).length > 1)
    out.name = L.duplicate
  // 堆栈保存还会调用 NormalizeAndValidateCheck，其单次上限为 120 秒。
  if (!integer(row.timeoutSeconds, 120)) out.timeout = L.timeoutError
  const c = row.config
  if (row.checkType === 'http') {
    const error = Object.values(httpErrors(c)).find(Boolean)
    if (error) out.config = error
  }
  if (row.checkType === 'script') {
    const error = problem(c)
    if (error) out.config = error
  }
  if (row.checkType === 'tcp') {
    if (!validString(c.host) || !String(c.host).trim() || /[\s/]/.test(String(c.host).trim()))
      out.host = L.hostError
    if (!integer(c.port, 65535)) out.port = L.portError
  }
  if (row.checkType === 'process') {
    if (![c.processName, c.processPattern].every((v) => v === undefined || validString(v)))
      out.process = L.invalid
    else if (!String(c.processName ?? '').trim() && !String(c.processPattern ?? '').trim())
      out.process = L.either
    if (!integer(c.minInstances, 1000)) out.instances = L.instancesError
  }
  return out
}

export function staleScript(row: Draft, session?: object) {
  return row.checkType === 'script' && !!row[scriptSession] && row[scriptSession] !== session
}

export function checked(rows: Draft[], session?: object): StackOpsCheck[] | undefined {
  if (
    rows.length <= 64 &&
    rows.every(
      (row): row is Draft & StackOpsCheck =>
        !staleScript(row, session) && !Object.keys(errors(row, rows)).length,
    )
  ) {
    return rows.map((row) => {
      if (!row[scriptSession]) return row
      const clean = { ...row }
      delete clean[scriptSession]
      return clean
    })
  }
}
