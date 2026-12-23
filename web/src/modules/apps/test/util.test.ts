// 应用部署纯辅助函数单元测试。
import { describe, expect, it } from 'vitest'
import { statusOf } from '@/lib/status'
import {
  eventsToLogLines,
  generateStackName,
  hasDependencyCycle,
  moveItem,
  parseBulkParams,
  readTargetReadback,
} from '../util'

describe('apps/util', () => {
  it('脚本退出码必须同时符合目标终态、回执结果和执行类型', () => {
    const code = (
      status: string,
      success: boolean,
      exitCode: number,
      kind = 'script',
      canceled = false,
    ) => {
      const target = { status, output: { success, exitCode, canceled } }
      return readTargetReadback(target, kind).exitCode
    }
    expect(code('succeeded', true, 0)).toBe(0)
    expect(code('failed', false, 42)).toBe(42)
    expect(code('succeeded', true, 42)).toBeUndefined()
    expect(code('failed', false, 0)).toBeUndefined()
    expect(code('unconfirmed', true, 0)).toBeUndefined()
    expect(code('failed', false, 42, 'script', true)).toBeUndefined()
    expect(code('succeeded', true, 0, 'sendAPI')).toBeUndefined()
  })

  it('generates deterministic stack name from date', () => {
    const dt = new Date(2026, 11, 12, 9, 5, 3)
    expect(generateStackName(dt)).toBe('job-20261212-090503')
  })

  it('parses bulk key=value parameters ignoring comments and blank lines', () => {
    const rows = parseBulkParams(
      '# comment\n\nAPP_PORT=8080\nENV=prod\nAPP_PORT=9090\ninvalid_line\n',
    )
    expect(rows).toEqual([
      { key: 'APP_PORT', defaultValue: '9090' },
      { key: 'ENV', defaultValue: 'prod' },
    ])
  })

  it('moves step items safely and detects dependency cycles', () => {
    expect(moveItem(['a', 'b', 'c'], 2, 0)).toEqual(['c', 'a', 'b'])
    expect(moveItem(['a', 'b'], 0, 5)).toEqual(['a', 'b'])

    expect(
      hasDependencyCycle([
        { key: 's1', dependsOn: [] },
        { key: 's2', dependsOn: ['s1'] },
        { key: 's3', dependsOn: ['s2'] },
      ]),
    ).toBe(false)

    expect(
      hasDependencyCycle([
        { key: 's1', dependsOn: ['s2'] },
        { key: 's2', dependsOn: ['s1'] },
      ]),
    ).toBe(true)
  })

  it('maps run events to log lines', () => {
    const lines = eventsToLogLines([
      { seq: 1, eventType: 'run.started', status: 'running', message: 'started' },
      { seq: 2, eventType: 'step.failed', status: 'failed', message: 'boom' },
    ])
    expect(lines[0]?.level).toBe('system')
    expect(lines[1]?.level).toBe('error')
    expect(statusOf('execution', 'succeeded').tone).toBe('success')
    expect(statusOf('execution', 'manual_intervention').tone).toBe('warning')
  })
})
