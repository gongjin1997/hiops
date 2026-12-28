// 资产管理纯辅助函数的单元测试。
import { describe, expect, it } from 'vitest'
import { statusOf } from '@/lib/status'
import { buildEnrollCommand, buildEnrollTicket, formatMemoryBytes, isValidIpAddress } from '../util'

describe('assets/util', () => {
  it('validates IPv4 and IPv6 addresses', () => {
    expect(isValidIpAddress('10.18.0.12')).toBe(true)
    expect(isValidIpAddress('255.255.255.0')).toBe(true)
    expect(isValidIpAddress('fe80::1')).toBe(true)
    expect(isValidIpAddress('2001:db8::ff00:42:8329')).toBe(true)
    expect(isValidIpAddress('::ffff:192.0.2.10')).toBe(true)
    for (const bad of [
      ':::',
      '1:2:3',
      '1::2::3',
      '127.1',
      '010.0.0.1',
      'fe80::1%eth0',
      '::ffff:256.0.0.1',
    ])
      expect(isValidIpAddress(bad)).toBe(false)
    expect(isValidIpAddress('256.0.0.1')).toBe(false)
    expect(isValidIpAddress('not-an-ip')).toBe(false)
    expect(isValidIpAddress('')).toBe(false)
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

  it('builds file-based enroll command', () => {
    const httpCmd = buildEnrollCommand('http://10.0.0.5:8080')
    expect(httpCmd).toContain('--allow-http')
    expect(httpCmd).toContain('chmod 600 ./enroll-ticket.json')
    expect(httpCmd).toContain('--ticket-file ./enroll-ticket.json')
    expect(httpCmd).not.toMatch(/--(server|name|address|target|token-file)\b/)
    expect(httpCmd).not.toContain('--token ')

    const rootCmd = buildEnrollCommand('https://ops.example.com', 'system')
    expect(rootCmd).toContain('chown 0:0 ./enroll-ticket.json &&')
    expect(rootCmd).toContain('--ticket-file ./enroll-ticket.json --system &&')
    const httpsCmd = buildEnrollCommand('https://ops.example.com')
    expect(httpsCmd).not.toContain('--system')
    expect(httpsCmd).not.toContain('--allow-http')
  })
})

it('签发响应只转换为节点可读的八字段票据', () => {
  const origin = 'https://ops.example.com'
  const record = {
    id: 'enrollment',
    nodeId: 'node',
    name: 'host',
    address: '192.0.2.15',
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
