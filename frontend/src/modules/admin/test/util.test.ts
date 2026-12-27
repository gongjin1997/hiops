// @vitest-environment node
// 系统管理分组纯辅助函数单测：环境三档级别映射、账号状态、令牌健康度、多行列表与字节格式化。
import { describe, expect, it } from 'vitest'
import { statusOf } from '@/lib/status'
import {
  accountDisplayStatus,
  accountPasswordTag,
  computeTokenHealth,
  formatBytes,
  normalizeEnvRole,
  parseLineList,
} from '../util'

describe('系统管理辅助函数', () => {
  it('将后端环境角色正确归入三档环境级别', () => {
    expect(normalizeEnvRole('admin')).toBe('admin')
    expect(normalizeEnvRole('operator')).toBe('operator')
    expect(normalizeEnvRole('viewer')).toBe('viewer')
    expect(normalizeEnvRole('auditor')).toBe('viewer')
    expect(normalizeEnvRole(undefined)).toBe('viewer')
  })

  it('账号状态：锁定期内显示已锁定，临时密码过期优先于须改密，已停用不加须改密', () => {
    const now = Date.UTC(2026, 11, 12, 0, 0, 0)
    const later = new Date(now + 3600_000).toISOString()
    const earlier = new Date(now - 60_000).toISOString()
    expect(accountDisplayStatus({ status: 'active', lockedUntil: later }, now)).toBe('locked')
    expect(accountDisplayStatus({ status: 'active', lockedUntil: earlier }, now)).toBe('active')
    expect(accountDisplayStatus({ status: 'disabled', lockedUntil: later }, now)).toBe('disabled')
    expect(statusOf('account', 'locked').tone).toBe('warning')
    expect(statusOf('account', 'pending').tone).toBe('warning')
    expect(statusOf('account', 'active').tone).toBe('success')
    expect(statusOf('account', 'disabled').tone).toBe('neutral')
    expect(
      accountPasswordTag(
        { status: 'active', mustChangePassword: true, tempPasswordExpiresAt: earlier },
        now,
      ),
    ).toBe('tempExpired')
    expect(
      accountPasswordTag(
        { status: 'active', mustChangePassword: true, tempPasswordExpiresAt: later },
        now,
      ),
    ).toBe('mustChange')
    expect(accountPasswordTag({ status: 'pending' }, now)).toBe('mustChange')
    expect(accountPasswordTag({ status: 'disabled', mustChangePassword: true }, now)).toBeNull()
    expect(accountPasswordTag({ status: 'active' }, now)).toBeNull()
  })

  it('正确映射集成状态到视觉语义色', () => {
    expect(statusOf('integration', 'configured_tested').tone).toBe('success')
    expect(statusOf('integration', 'configured_untested').tone).toBe('warning')
    expect(statusOf('integration', 'test_failed').tone).toBe('error')
    expect(statusOf('integration', 'unconfigured').tone).toBe('neutral')
  })

  it('正确判定访问令牌的有效、即将到期、已过期与已吊销状态', () => {
    const now = Date.UTC(2026, 11, 12, 0, 0, 0)
    expect(computeTokenHealth('2027-01-01T00:00:00Z', '2026-12-01T00:00:00Z', now)).toBe('revoked')
    expect(computeTokenHealth('2026-12-11T00:00:00Z', null, now)).toBe('expired')
    expect(computeTokenHealth('2026-12-15T00:00:00Z', null, now)).toBe('expiring')
    expect(computeTokenHealth('2027-06-01T00:00:00Z', null, now)).toBe('active')
    expect(statusOf('tokenHealth', 'expiring').tone).toBe('warning')
    expect(statusOf('tokenHealth', 'expired').tone).toBe('error')
  })

  it('多行列表解析自动去空白与去重', () => {
    expect(parseLineList(' 10.0.0.1 \n10.0.0.2, 10.0.0.1\r\n\nexample.com ')).toEqual([
      '10.0.0.1',
      '10.0.0.2',
      'example.com',
    ])
  })

  it('字节数格式化清晰准确', () => {
    expect(formatBytes(0)).toBe('0 B')
    expect(formatBytes(512)).toBe('512 B')
    expect(formatBytes(2048)).toBe('2.0 KiB')
    expect(formatBytes(5 * 1024 * 1024)).toBe('5.0 MiB')
  })
})
