// 资产管理纯辅助函数：主机蜂窝状态判定、校验与字节格式化（零 UI 依赖）。
import type { EnrollRecord } from '@/api/schema'

/** IPv4 必须是四段十进制。IPv6 交给浏览器的地址解析器，拒绝端口、域名和区域标识。 */
export function isValidIpAddress(raw: string): boolean {
  const s = raw.trim()
  if (!s.includes(':')) {
    const parts = s.split('.')
    return (
      parts.length === 4 &&
      parts.every((oct) => /^(0|[1-9]\d{0,2})$/.test(oct) && Number(oct) <= 255)
    )
  }
  if (!/^[\da-f:.]+$/i.test(s)) return false
  try {
    return !!new URL(`http://[${s}]/`).hostname
  } catch {
    return false
  }
}

/** 将字节数格式化为 GiB / MiB。 */
export function formatMemoryBytes(bytes?: number): string {
  if (!bytes || bytes <= 0) return ''
  const gib = bytes / (1024 * 1024 * 1024)
  if (gib >= 1) return `${Number(gib.toFixed(gib >= 10 ? 0 : 1))} GiB`
  return `${Math.round(bytes / (1024 * 1024))} MiB`
}

export const enrollmentFilename = 'enroll-ticket.json'

/** 只发送 EnrollTicket 的八个字段。节点拒绝签发记录的 status 等额外字段。 */
export function buildEnrollTicket(origin: string, record: EnrollRecord): string | null {
  const { id, nodeId, name, address, expiresAt, token } = record
  if (
    record.status !== 'issued' ||
    !token ||
    !/^[!-~]{32,512}$/.test(token) ||
    !id ||
    !nodeId ||
    !name ||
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
