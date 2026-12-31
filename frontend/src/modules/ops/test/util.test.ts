// 运维作业纯辅助函数单元测试。
import { describe, expect, it } from 'vitest'
import { statusOf } from '@/lib/status'
import { isValidAbsolutePath, parseOctalMode } from '../util'
import { scriptCodeLanguage } from '@/domain/Scripts/ScriptContent'

describe('ops/util', () => {
  it('validates absolute paths and rejects traversal', () => {
    expect(isValidAbsolutePath('/etc/app/config.ini')).toBe(true)
    expect(isValidAbsolutePath('/var/log/a.log')).toBe(true)
    expect(isValidAbsolutePath('relative/path')).toBe(false)
    expect(isValidAbsolutePath('/etc/../passwd')).toBe(false)
    expect(isValidAbsolutePath('/')).toBe(false)
    for (const path of ['/a/.', '/a//b', '/a/', '/a\\b', '/a\nb', '/a\tb', '/' + '界'.repeat(342)])
      expect(isValidAbsolutePath(path)).toBe(false)
    expect(isValidAbsolutePath('/' + '界'.repeat(341))).toBe(true)
  })

  it('parses octal file modes safely', () => {
    expect(parseOctalMode('0644')).toBe(0o644)
    expect(parseOctalMode('755')).toBe(0o755)
    expect(parseOctalMode('999')).toBe(0o644)
  })

  it('maps script languages and unified status dictionary', () => {
    expect(scriptCodeLanguage('python')).toBe('python')
    expect(scriptCodeLanguage('python3')).toBe('python')
    expect(scriptCodeLanguage('shell')).toBe('shell')
    expect(scriptCodeLanguage(undefined)).toBe('shell')

    expect(statusOf('execution', 'succeeded').tone).toBe('success')
    expect(statusOf('execution', 'unconfirmed').tone).toBe('warning')
    expect(statusOf('execution', 'manual_intervention').tone).toBe('warning')
    expect(statusOf('script', 'approved').tone).toBe('success')
    expect(statusOf('script', 'revoked').tone).toBe('neutral')
  })
})
