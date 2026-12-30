// 领域样例只验证日历展示与提交体，不计算调度器的下一次执行时间。
import { describe, expect, it } from 'vitest'
import {
  atWeekday,
  localTimeAt,
  occurrenceReasonText,
  parseLocalStart,
  ruleText,
  scheduleInput,
  zoneOptions,
} from '../schedule'

describe('定时任务的计划时区', () => {
  it('同一时刻在现场已到周一，在浏览器所在地区仍是周日', () => {
    const instant = new Date('2027-01-03T10:15:00Z')
    expect(localTimeAt(instant, 'Pacific/Kiritimati')).toBe('2027-01-04T00:15')
    expect(localTimeAt(instant, 'America/Los_Angeles')).toBe('2027-01-03T02:15')
    expect(ruleText('weekly', '2027-01-04T00:15')).toBe('每周一 00:15')
    expect(ruleText('weekly', '2027-01-03T23:59')).toBe('每周日 23:59')
  })

  it('默认时间从真实时刻加 30 分钟再转换，跨年、半小时时差与夏令时均保留', () => {
    expect(localTimeAt(new Date('2026-12-31T18:15:00Z'), 'Asia/Kolkata', 30)).toBe(
      '2027-01-01T00:15',
    )
    expect(localTimeAt(new Date('2027-03-14T06:45:00Z'), 'America/New_York', 30)).toBe(
      '2027-03-14T03:15',
    )
    expect(parseLocalStart('2027-03-14T02:30')).toBe('2027-03-14T02:30')
    expect(
      zoneOptions('Asia/Kathmandu').find((z) => z.value === 'Asia/Kathmandu')?.label,
    ).toContain('Asia/Kathmandu')
  })

  it('只在本地日历内改星期，保持时分，已过的时点顺延至下一周', () => {
    const now = parseLocalStart('2027-01-01T09:21')!
    const monday = parseLocalStart('2027-01-04T00:15')!
    const sunday = atWeekday(monday, 0, now)!
    expect(sunday).toBe('2027-01-10T00:15')
    expect(atWeekday(sunday, 1, now)).toBe('2027-01-04T00:15')
    expect(atWeekday(now, 5, now)).toBe('2027-01-08T09:21')
    expect(atWeekday(now, 4, now)).toBe('2027-01-07T09:21')
  })

  it('不将无效时间自动校正为其他日期，也不以浏览器时间代替无效时区', () => {
    for (const raw of [
      '2027-02-29T12:34',
      '2027-04-01T24:00',
      '2027-04-01T06:60',
      '2027-04-01T06:00:00',
    ]) {
      expect(parseLocalStart(raw)).toBeNull()
    }
    expect(parseLocalStart('2027-01-04T00:15Z')).toBeNull()
    expect(localTimeAt(new Date('invalid'), 'UTC')).toBeNull()
    expect(localTimeAt(new Date(), 'Invalid/Site')).toBeNull()
    expect(ruleText('weekly', '2027-02-29T12:34')).not.toMatch(/每周[一二三四五六日]/)
  })

  it.each(['once', 'daily', 'weekly'] as const)(
    '按原接口提交 %s 的固定修订、时区和策略，不提交独立星期',
    (kind) => {
      const localStart = '2028-02-29T23:05'
      const v = {
        name: ' 例行核对 ',
        templateKey: 'audit:3',
        kind,
        timezone: 'Asia/Tokyo',
        localStart: parseLocalStart(localStart)!,
        missedPolicy: 'latest' as const,
      }
      expect(scheduleInput(v)).toEqual({
        name: '例行核对',
        templateId: 'audit',
        revision: 3,
        kind,
        timezone: 'Asia/Tokyo',
        localStart,
        missedPolicy: 'latest',
        bindings: {},
      })
    },
  )

  it('触发记录说明按状态区分当前已受理原因与保留的历史受阻原因', () => {
    expect(
      occurrenceReasonText({
        state: 'started',
        reason: '已重新核验并受理编排',
        blockedReason: '节点已停用',
      }),
    ).toBe('已重新核验并受理编排（原受阻原因：节点已停用）')
    expect(
      occurrenceReasonText({
        state: 'started',
        reason: '已受理编排运行',
        blockedReason: '',
      }),
    ).toBe('已受理编排运行')
    expect(
      occurrenceReasonText({
        state: 'started',
        reason: '',
        blockedReason: '节点已停用',
      }),
    ).toBe('原受阻原因：节点已停用')
    expect(
      occurrenceReasonText({
        state: 'blocked',
        reason: '忽略',
        blockedReason: '节点已停用',
      }),
    ).toBe('节点已停用')
    expect(
      occurrenceReasonText({
        state: 'skipped',
        reason: '上一次运行尚未结束，跳过本次',
        blockedReason: '历史受阻不应覆盖跳过说明',
      }),
    ).toBe('上一次运行尚未结束，跳过本次')
  })
})
