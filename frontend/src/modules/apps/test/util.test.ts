// 应用部署纯辅助函数单元测试。
import { describe, expect, it } from 'vitest'
import { msg } from '@/i18n'
import { statusOf } from '@/lib/status'
import type { Target } from '@/api/schema'
import { eventsToLogLines, generateStackName, moveItem, readTargetReadback } from '../util'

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

  it('moves step items safely', () => {
    expect(moveItem(['a', 'b', 'c'], 2, 0)).toEqual(['c', 'a', 'b'])
    expect(moveItem(['a', 'b'], 0, 5)).toEqual(['a', 'b'])
  })

  it('maps run events to log lines', () => {
    const at = '2026-12-28T02:00:00Z'
    const run = { createdAt: at, envId: 'env', runId: 'run' }
    const lines = eventsToLogLines([
      { ...run, seq: 1, eventType: 'run.started', status: 'running', message: 'started' },
      { ...run, seq: 2, eventType: 'step.failed', status: 'failed', message: 'boom' },
      { ...run, seq: 3, eventType: 'target.dispatched', status: 'running' },
      { ...run, seq: 4, eventType: 'target.cancel_requested', status: 'unconfirmed' },
      { ...run, seq: 5, eventType: 'target.manual_intervention', status: 'manual_intervention' },
    ])
    expect(lines[0]).toEqual({
      at,
      level: 'system',
      text: `[${msg.apps.stacks.eventTypes['run.started']} · ${statusOf('execution', 'running').label}] started`,
    })
    expect(lines[1]?.level).toBe('error')
    expect(lines.slice(2).map((x) => x.level)).toEqual(['info', 'warn', 'warn'])
    expect(lines[2].text).toContain('已下发到目标')
    expect(lines[3].text).toContain('请求取消目标任务')
    expect(lines[4].text).toContain('目标等待人工处理')
    // 写明是哪一步、哪台机器，脚本输出拆成行，像在说错误的行标红
    const steps = [
      { id: 's1', name: '安装', targets: [{ id: 't1', targetKey: 'app-01' } as Target] },
    ]
    const failed = eventsToLogLines(
      [
        {
          ...run,
          seq: 3,
          eventType: 'target.failed',
          status: 'failed',
          stepId: 's1',
          targetId: 't1',
          message: '脚本没有成功\r\nstarting\nport already in use: error\n',
        },
      ],
      steps,
    )
    expect(failed.map((line) => line.level)).toEqual(['error', 'info', 'error'])
    expect(failed[0].text).toMatch(/\] \(安装 app-01\) 脚本没有成功$/)
    expect(failed[1]).toEqual({ level: 'info', text: 'starting' })
    expect(statusOf('execution', 'succeeded').tone).toBe('success')
    expect(statusOf('execution', 'manual_intervention').tone).toBe('warning')
  })
})
