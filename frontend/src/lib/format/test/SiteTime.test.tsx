import { act, cleanup, fireEvent, render, screen } from '@testing-library/react'
import { TestShell } from '@/testing/shell'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, expect, it, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { appQueryClient } from '@/lib/query'
import { calendarDay, executionBoundary, siteTimezone } from '../calendar'
import {
  EMPTY,
  formatDate,
  formatRelative,
  formatTime,
  isInstant,
  secondsBetween,
  timeHint,
} from '../index'
import { Time, UpdatedAt } from '@/kit'

afterEach(() => {
  cleanup()
  appQueryClient.clear()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

it.each([
  ['Asia/Shanghai', '2024-02-29', '2024-02-28T16:00:00.000Z', '2024-02-29T15:59:59.999999999Z', 24],
  [
    'America/New_York',
    '2024-03-10',
    '2024-03-10T05:00:00.000Z',
    '2024-03-11T03:59:59.999999999Z',
    23,
  ],
  [
    'America/New_York',
    '2024-11-03',
    '2024-11-03T04:00:00.000Z',
    '2024-11-04T04:59:59.999999999Z',
    25,
  ],
  [
    'Australia/Lord_Howe',
    '2024-10-06',
    '2024-10-05T13:30:00.000Z',
    '2024-10-06T12:59:59.999999999Z',
    23.5,
  ],
  [
    'Asia/Kathmandu',
    '2024-01-01',
    '2023-12-31T18:15:00.000Z',
    '2024-01-01T18:14:59.999999999Z',
    24,
  ],
  [
    'America/Sao_Paulo',
    '2018-11-04',
    '2018-11-04T03:00:00.000Z',
    '2018-11-05T01:59:59.999999999Z',
    23,
  ],
  ['UTC', '2024-12-31', '2024-12-31T00:00:00.000Z', '2024-12-31T23:59:59.999999999Z', 24],
])('%s 的 %s 使用真实自然日边界', (zone, label, first, last, hours) => {
  expect(executionBoundary(label, zone, false)).toBe(first)
  expect(executionBoundary(label, zone, true)).toBe(last)
  expect((Date.parse(last) + 1 - Date.parse(first)) / 3600000).toBe(hours)
  expect(formatDate(first, zone)).toBe(label)
  expect(formatDate(last, zone)).toBe(label)
  expect(formatDate(new Date(Date.parse(last) + 1), zone)).toBe(calendarDay(label, 1))
})

it('日历标签校验及旧地址不受浏览器时区影响', () => {
  expect(calendarDay('2024-03-01', -1)).toBe('2024-02-29')
  expect(calendarDay('2023-02-29')).toBeUndefined()
  expect(calendarDay('2024-04-31')).toBeUndefined()
  expect(calendarDay('2025-01-01', -1)).toBe('2024-12-31')
  expect(formatDate('2024-02-29', 'America/Los_Angeles')).toBe('2024-02-29')
  expect(executionBoundary(undefined, 'Asia/Tokyo', true)).toBeUndefined()
  expect(executionBoundary(' 2024-03-10 ', 'Asia/Tokyo', false)).toBe('2024-03-09T15:00:00.000Z')
  expect(executionBoundary('9999-12-31', 'Asia/Shanghai', true)).toBe(
    '9999-12-31T15:59:59.999999999Z',
  )
  expect(executionBoundary('2024-04-31', 'UTC', false)).toBe('2024-04-31')
  expect(executionBoundary('2024-03-10T01:05:00-05:00', 'Asia/Tokyo', true)).toBe(
    '2024-03-10T01:05:00-05:00',
  )
})

it('没有设置时按上海，现场显式选择 UTC 仍有效。秒、毫秒、日期对象与含偏移时间一致', () => {
  const at = new Date('2024-02-29T16:00:05Z')
  expect(siteTimezone(' ')).toBe('Asia/Shanghai')
  for (const v of [
    at,
    at.valueOf(),
    at.valueOf() / 1000,
    '2024-02-29T11:00:05-05:00',
    '2024-02-29T16:00:05.000000Z',
  ]) {
    expect(formatTime(v)).toBe('2024-03-01 00:00:05')
  }
  appQueryClient.setQueryData(authKeys.bootstrap, { site: { timezone: 'UTC' } })
  expect(formatTime(at)).toBe('2024-02-29 16:00:05')
  appQueryClient.setQueryData(authKeys.bootstrap, { site: { timezone: 'America/New_York' } })
  expect(formatTime(at)).toBe('2024-02-29 11:00:05')
  expect(formatTime(at, 'Bad/Time')).toBe(EMPTY)
  for (const v of [0, '', null, 'bad', '0001-01-01', '0001-01-01T00:00:00Z'])
    expect(formatTime(v)).toBe(EMPTY)
})

it('没有时区的时间和无效日期不能当成真实发生的时间', () => {
  for (const raw of ['2024-02-29 16:00:05', '2024-02-29T16:00:05', '2023-02-29T01:00:00Z']) {
    expect(formatTime(raw, 'UTC')).toBe(EMPTY)
    expect(secondsBetween(raw)).toBeNull()
    expect(secondsBetween('2024-02-28T10:00:00Z', raw)).toBeNull()
  }
  expect(formatTime('2024-02-29', 'UTC')).toBe('2024-02-29 00:00:00')
  expect(secondsBetween('2024-02-28T10:00:00.1Z', '2024-02-28T10:00:02Z')).toBe(1)
})

it('相对时间按现场判断今天和昨天，时长仍按真实瞬时', () => {
  const now = new Date('2024-03-10T07:30:00Z')
  const zone = 'America/New_York'
  expect(formatRelative('2024-03-10T04:30:00Z', now, zone)).toBe('昨天 23:30')
  expect(formatRelative('2024-03-10T04:30:00Z', now, 'Asia/Shanghai')).toBe('今天 12:30')
  expect(formatRelative('2024-03-10T06:59:00Z', now, zone)).toBe('31 分钟前')
  expect(formatRelative('2024-03-10T07:29:58Z', now, zone)).toBe('刚刚')
  expect(secondsBetween('2024-03-10T06:59:59Z', '2024-03-10T07:00:01Z')).toBe(2)
})

it('同区只为相对时间提示完整值，异区提示本机时间', () => {
  const at = '2024-02-29T16:05:06Z'
  expect(timeHint(at, 'Asia/Shanghai', false, 'Asia/Shanghai')).toBeUndefined()
  expect(timeHint(at, 'Asia/Shanghai', true, 'Asia/Shanghai')).toBe('2024-03-01 00:05:06')
  expect(timeHint(at, 'Asia/Shanghai', true, 'America/New_York')).toBe(
    '2024-03-01 00:05:06 · 本机时间 2024-02-29 11:05:06（America/New_York）',
  )
  expect(timeHint('', 'Asia/Shanghai', true, 'UTC')).toBeUndefined()
})

it('Time、更新时间随配置刷新，悬停可见本机时间，展示组件不请求接口', async () => {
  const at = '2024-01-01T00:12:34Z'
  const local = Intl.DateTimeFormat().resolvedOptions().timeZone
  const zone = local === 'Asia/Tokyo' ? 'Asia/Shanghai' : 'Asia/Tokyo'
  const client = new QueryClient()
  client.setQueryData(authKeys.bootstrap, { site: { timezone: zone } })
  vi.stubGlobal('fetch', vi.fn())
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <Time value={at} />
        <UpdatedAt at={Date.parse(at)} />
      </QueryClientProvider>
    </TestShell>,
  )
  const full = formatTime(at, zone)
  const hint = '本机时间 ' + formatTime(at, local) + '（' + local + '）'
  expect(screen.getByText('更新于 ' + full.slice(-8)).title).toBe(hint)
  fireEvent.focus(screen.getByText(full))
  expect((await screen.findByRole('tooltip')).textContent).toContain(hint)
  await act(async () => {
    client.setQueryData(authKeys.bootstrap, { site: { timezone: 'America/New_York' } })
  })
  expect(await screen.findByText('2023-12-31 19:12:34')).toBeTruthy()
  expect(screen.getByText('更新于 19:12:34')).toBeTruthy()
  expect(fetch).not.toHaveBeenCalled()
})

it('跨年与整日跳过不借用隔天的执行', () => {
  const first = executionBoundary('2011-12-30', 'Pacific/Apia', false)!
  const last = executionBoundary('2011-12-30', 'Pacific/Apia', true)!
  expect(first).toBe('2011-12-30T10:00:00.000Z')
  expect(last).toBe('2011-12-30T09:59:59.999999999Z')
  expect(formatDate('2024-12-31T15:00:00Z', 'Asia/Tokyo')).toBe('2025-01-01')
})

it('回拨重复的 01 点保留两个瞬时及本机时间差', () => {
  const first = '2024-11-03T05:30:00Z',
    second = '2024-11-03T06:30:00Z',
    site = 'America/New_York'
  expect(formatTime(first, site)).toBe('2024-11-03 01:30:00')
  expect(formatTime(second, site)).toBe(formatTime(first, site))
  expect(timeHint(first, site, false, 'UTC')).toContain('05:30:00')
  expect(timeHint(second, site, false, 'UTC')).toContain('06:30:00')
})

it('回执计时只认带时区的有效时间点，支持数据库微秒和接口纳秒', () => {
  for (const value of [
    '2026-12-12T23:19:55.123456+08:00',
    '2024-02-29T08:09:11.123456789Z',
    '2026-01-04T10:12:14-04:00',
  ])
    expect(isInstant(value)).toBe(true)
  for (const value of [
    1,
    null,
    undefined,
    '1',
    '2026-01-01',
    '0001-01-01T00:00:00Z',
    '2026-02-29T00:00:00Z',
    '2025-10-14T12:00:00',
    '2025-10-14T24:00:00Z',
    '2025-10-14T10:00:00+25:00',
  ])
    expect(isInstant(value)).toBe(false)
})
