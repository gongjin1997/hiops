// 资产管理纯辅助函数：主机蜂窝状态判定、校验与字节格式化（零 UI 依赖）。
import type { Enrollment } from './api'

/** 校验简单 IPv4 或 IPv6 地址。 */
export function isValidIpAddress(raw: string): boolean {
  const s = raw.trim()
  if (!s) return false
  const v4 = /^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})$/.exec(s)
  if (v4) return v4.slice(1).every((oct) => Number(oct) >= 0 && Number(oct) <= 255)
  return /^[0-9a-fA-F:]+$/.test(s) && s.includes(':')
}

/** 校验 64 位小写或大写十六进制 SHA-256 摘要。 */
export function isValidSha256(raw: string): boolean {
  return /^[0-9a-fA-F]{64}$/.test(raw.trim())
}

/** 校验 Salt 受管文件来源/目标路径（与服务端 ValidSaltFileRule 同口径）。 */
export function isValidSaltFilePath(raw: string, prefix: string): boolean {
  const value = raw.trim()
  if (!value.startsWith(prefix) || value.length > 512) return false
  const relative = value.slice(prefix.length)
  if (!relative) return false
  return relative.split('/').every((seg) => /^[A-Za-z0-9_][A-Za-z0-9._-]{0,127}$/.test(seg))
}

/** 校验资产模型编码（字母开头，仅字母/数字/下划线）。 */
export function isValidModelCode(raw: string): boolean {
  return /^[A-Za-z][A-Za-z0-9_]{1,63}$/.test(raw.trim())
}

/** 将字节数格式化为 GiB / MiB。 */
export function formatMemoryBytes(bytes?: number): string {
  if (!bytes || bytes <= 0) return ''
  const gib = bytes / (1024 * 1024 * 1024)
  if (gib >= 1) return `${gib.toFixed(gib >= 10 ? 0 : 1)} GiB`
  return `${Math.round(bytes / (1024 * 1024))} MiB`
}

/** 拆分多行非空列表。 */
export function splitLines(raw?: string): string[] {
  if (!raw) return []
  return [
    ...new Set(
      raw
        .split(/\r?\n/)
        .map((x) => x.trim())
        .filter(Boolean),
    ),
  ]
}

export const enrollmentFilename = 'enroll-ticket.json'

/** 只发送 EnrollTicket 的九个字段。节点拒绝签发记录的 status 等额外字段。 */
export function buildEnrollTicket(origin: string, record: Enrollment): string | null {
  const { id, nodeId, name, address, environment, expiresAt, token } = record
  if (
    record.status !== 'issued' ||
    !token ||
    !/^[!-~]{32,512}$/.test(token) ||
    !id ||
    !nodeId ||
    !name ||
    !environment ||
    !address ||
    !isValidIpAddress(address) ||
    !expiresAt ||
    !Number.isFinite(Date.parse(expiresAt))
  )
    return null
  try {
    const server = new URL(origin)
    if (!['https:', 'http:'].includes(server.protocol) || server.origin !== origin) return null
    return JSON.stringify({
      version: 1,
      server: server.origin,
      id,
      nodeId,
      name,
      address,
      environment,
      expiresAt,
      token,
    })
  } catch {
    return null
  }
}

/** 装成当前账号的服务，还是 root 的系统服务。 */
export type AgentInstall = 'user' | 'system'

/** 命令行只使用固定文件名，不拼接票据、主机名或地址。 */
export function buildEnrollCommand(origin: string, install: AgentInstall = 'user'): string {
  const httpFlag = origin.startsWith('http://') ? ' --allow-http' : ''
  const ticket = './' + enrollmentFilename
  // 节点程序只读归自己所有的凭证文件。root 安装时，文件可能是别的账号传上去的。
  const owner = install === 'system' ? `chown 0:0 ${ticket} &&\n` : ''
  const system = install === 'system' ? ' --system' : ''
  return `${owner}chmod 600 ${ticket} &&\nchmod u+x ./hiops-agent &&\n./hiops-agent enroll --ticket-file ${ticket}${system}${httpFlag} &&\nrm -f ${ticket}`
}
