// 资产管理纯辅助函数的单元测试。
import { describe, expect, it } from 'vitest'
import { statusOf } from '@/lib/status'
import {
  buildCsv,
  buildEnrollCommand,
  buildEnrollTicket,
  formatMemoryBytes,
  isValidIpAddress,
  isValidModelCode,
  isValidSaltFilePath,
  isValidSha256,
  splitLines,
} from '../util'

describe('assets/util', () => {
  it('validates IPv4 and IPv6 addresses', () => {
    expect(isValidIpAddress('10.18.0.12')).toBe(true)
    expect(isValidIpAddress('255.255.255.0')).toBe(true)
    expect(isValidIpAddress('fe80::1')).toBe(true)
    expect(isValidIpAddress('256.0.0.1')).toBe(false)
    expect(isValidIpAddress('not-an-ip')).toBe(false)
    expect(isValidIpAddress('')).toBe(false)
  })

  it('validates SHA-256 and model code', () => {
    expect(isValidSha256('a'.repeat(64))).toBe(true)
    expect(isValidSha256('A1'.repeat(32))).toBe(true)
    expect(isValidSha256('a'.repeat(63))).toBe(false)
    expect(isValidSha256('z'.repeat(64))).toBe(false)

    expect(isValidModelCode('host_server_01')).toBe(true)
    expect(isValidModelCode('1bad')).toBe(false)
    expect(isValidModelCode('a')).toBe(false)
    expect(isValidModelCode('bad-code')).toBe(false)

    expect(isValidSaltFilePath('salt://file/p609/app.conf', 'salt://file/')).toBe(true)
    expect(isValidSaltFilePath('/opt/hiops/files/p609/app.conf', '/opt/hiops/files/')).toBe(true)
    for (const bad of [
      'salt://app.conf',
      'salt://file/',
      'salt://file/../etc/passwd',
      'salt://file/sub/../a.conf',
      'salt://file/a.conf?saltenv=other',
      'salt://file/%2e%2e/a.conf',
      'salt://file/.hidden',
      'salt://file/' + 'a/'.repeat(256) + 'b',
    ]) {
      expect(isValidSaltFilePath(bad, 'salt://file/')).toBe(false)
    }
    for (const bad of [
      '/tmp/app.conf',
      '/opt/hiops/files/',
      '/opt/hiops/files/../etc/passwd',
      '/opt/hiops/files/a//b',
    ]) {
      expect(isValidSaltFilePath(bad, '/opt/hiops/files/')).toBe(false)
    }
  })

  it('formats memory bytes and status tones', () => {
    expect(formatMemoryBytes(undefined)).toBe('')
    expect(formatMemoryBytes(512 * 1024 * 1024)).toBe('512 MiB')
    expect(formatMemoryBytes(4 * 1024 * 1024 * 1024)).toBe('4.0 GiB')
    expect(formatMemoryBytes(32 * 1024 * 1024 * 1024)).toBe('32 GiB')

    expect(statusOf('hostLifecycle', 'active').tone).toBe('success')
    expect(statusOf('hostLifecycle', 'maintenance').tone).toBe('warning')
    expect(statusOf('hostLifecycle', 'planned').tone).toBe('processing')
    expect(statusOf('hostLifecycle', 'retired').tone).toBe('neutral')

    expect(statusOf('agent', 'online').tone).toBe('success')
    expect(statusOf('agent', 'offline').tone).toBe('error')
    expect(statusOf('enrollment', 'claimed').tone).toBe('processing')
  })

  it('escapes CSV cells and mitigates spreadsheet formula injection', () => {
    const csv = buildCsv(
      ['主机名', '说明'],
      [
        ['app-01', 'hello, "world"'],
        ['=CMD()', '+SUM(A1:A2)'],
      ],
    )
    expect(csv.startsWith('\uFEFF')).toBe(true)
    expect(csv).toContain('"hello, ""world"""')
    expect(csv).toContain("'=CMD()")
    expect(csv).toContain("'+SUM(A1:A2)")
  })

  it('splits deduplicated lines and builds file-based enroll command', () => {
    expect(splitLines('10.0.0.1/24\n\n 10.0.0.1/24 \r\n10.0.1.0/24')).toEqual([
      '10.0.0.1/24',
      '10.0.1.0/24',
    ])

    const httpCmd = buildEnrollCommand('http://10.0.0.5:8080')
    expect(httpCmd).toContain('--allow-http')
    expect(httpCmd).toContain('chmod 600 ./enroll-ticket.json')
    expect(httpCmd).toContain('--ticket-file ./enroll-ticket.json')
    expect(httpCmd).not.toMatch(/--(server|name|address|target|token-file)\b/)
    expect(httpCmd).not.toContain('--token ')

    const httpsCmd = buildEnrollCommand('https://ops.example.com')
    expect(httpsCmd).not.toContain('--allow-http')
  })
})

it('签发响应只转换为节点可读的九字段票据', () => {
  const origin = 'https://ops.example.com'
  const record = {
    id: 'enrollment',
    nodeId: 'node',
    name: 'host',
    address: '192.0.2.15',
    environment: 'staging',
    expiresAt: '2099-12-31T23:00:00Z',
    token: 'x'.repeat(48),
  }
  const issued = { ...record, status: 'issued', extra: 'ignore' }
  expect(JSON.parse(buildEnrollTicket(origin, issued)!)).toEqual({
    ...record,
    version: 1,
    server: origin,
  })
  expect(buildEnrollCommand(origin)).not.toContain(record.token)
  for (const changes of [
    { token: undefined },
    { nodeId: '' },
    { expiresAt: 'invalid' },
    { status: 'revoked' },
  ]) {
    expect(buildEnrollTicket(origin, { ...issued, ...changes })).toBeNull()
  }
  for (const invalid of ['file:///data', 'https://name@host', origin + '/path', 'invalid']) {
    expect(buildEnrollTicket(invalid, issued)).toBeNull()
  }
})
