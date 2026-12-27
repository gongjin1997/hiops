import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { authKeys } from '@/lib/auth'
import { siteBoundary } from '@/lib/format/calendar'
import { findOption } from '@/testing/select'
import { rangeToQuery, TimeRangeFilter } from '@/kit'
import type { RangeKey } from '../time-range'

afterEach(() => {
  cleanup()
  vi.useRealTimers()
  vi.restoreAllMocks()
})

function mountFilter(props: {
  zone: string
  range?: string
  from?: string
  to?: string
  allowAll?: boolean
  defaultRange?: RangeKey
  onChange?: (v: { range?: string; from?: string; to?: string }) => void
}) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(authKeys.bootstrap, { site: { timezone: props.zone } })
  const onChange = props.onChange ?? vi.fn()
  render(
    <>
      <QueryClientProvider client={client}>
        <TimeRangeFilter
          range={props.range}
          from={props.from}
          to={props.to}
          allowAll={props.allowAll}
          defaultRange={props.defaultRange}
          onChange={onChange}
        />
      </QueryClientProvider>
    </>,
  )
  return { onChange }
}

const cell = (day: string) => document.querySelector<HTMLElement>(`[data-day="${day}"]`)!
const filter = () => document.querySelector('[data-select]')!.textContent

describe('rangeToQuery 与 TimeRangeFilter 按现场时区换算', () => {
  it('浏览器与现场不同时区时，今天的起点按现场日界计算且快捷项只传 from', () => {
    // UTC 2026-12-17T15:30:00Z：Asia/Tokyo 已是 12-18 00:30，Asia/Shanghai 仍是 12-17 23:30
    const crossDay = new Date('2026-12-17T15:30:00.000Z')
    expect(rangeToQuery('today', undefined, undefined, '7d', 'Asia/Shanghai', crossDay)).toEqual({
      from: '2026-12-16T16:00:00.000Z',
    })
    expect(rangeToQuery('today', undefined, undefined, '7d', 'Asia/Tokyo', crossDay)).toEqual({
      from: '2026-12-17T15:00:00.000Z',
    })
    expect(rangeToQuery('7d', undefined, undefined, '7d', 'Asia/Shanghai', crossDay)).toEqual({
      from: '2026-12-10T15:30:00.000Z',
    })

    // UTC 2026-12-17T16:30:00Z：Asia/Shanghai 已进入 12-18 00:30，起点应为 16:00Z 而非东京 15:00Z
    const afterShanghaiMidnight = new Date('2026-12-17T16:30:00.000Z')
    expect(
      rangeToQuery('today', undefined, undefined, '7d', 'Asia/Shanghai', afterShanghaiMidnight),
    ).toEqual({
      from: '2026-12-17T16:00:00.000Z',
    })
  })

  it('自定义范围与夏令时起止按现场时区换算，且保留既有带偏移时间戳', () => {
    expect(
      rangeToQuery('custom', '2026-12-18 00:00:00', '2026-12-18 23:59:59', '7d', 'Asia/Shanghai'),
    ).toEqual({
      from: '2026-12-17T16:00:00.000Z',
      to: '2026-12-18T15:59:59.999999999Z',
    })
    expect(
      rangeToQuery('custom', '2026-12-18 08:00:00', '2026-12-18 18:00:00', '7d', 'Asia/Shanghai'),
    ).toEqual({
      from: '2026-12-18T00:00:00.000Z',
      to: '2026-12-18T10:00:00.999999999Z',
    })
    // 夏令时回拨重复时刻：起点取首次（EDT -04），终点取末次（EST -05）
    expect(siteBoundary('2024-11-03 01:30:00', 'America/New_York', false)).toBe(
      '2024-11-03T05:30:00.000Z',
    )
    expect(siteBoundary('2024-11-03 01:30:00', 'America/New_York', true)).toBe(
      '2024-11-03T06:30:00.999999999Z',
    )
    // 夏令时前跳空洞：取紧随其后的有效时刻 03:00 EDT（07:00Z）
    expect(siteBoundary('2024-03-10 02:30:00', 'America/New_York', false)).toBe(
      '2024-03-10T07:00:00.000Z',
    )
    // 纯日期不传 range 时自动按 custom 换算
    expect(rangeToQuery(undefined, '2024-03-10', '2024-03-10', 'all', 'America/New_York')).toEqual({
      from: '2024-03-10T05:00:00.000Z',
      to: '2024-03-11T03:59:59.999999999Z',
    })
    // 已有偏移的时间戳原样保留
    expect(
      rangeToQuery(
        'custom',
        '2024-02-29T23:30:00.123456789-08:00',
        undefined,
        'all',
        'Asia/Shanghai',
      ),
    ).toEqual({
      from: '2024-02-29T23:30:00.123456789-08:00',
      to: undefined,
    })
  })

  it('自定义范围标签与日历回显按现场时区，不随浏览器时区偏移', async () => {
    // 2026-12-17T15:30:00Z 在上海是 12-17 23:30，在东京是 12-18 00:30
    mountFilter({
      zone: 'Asia/Shanghai',
      range: 'custom',
      from: '2026-12-17T15:30:00.000Z',
      to: '2026-12-17T15:59:59.000Z',
    })
    expect(filter()).toContain('时间：12-17 至 12-17')

    cleanup()
    mountFilter({
      zone: 'Asia/Tokyo',
      range: 'custom',
      from: '2026-12-17T15:30:00.000Z',
      to: '2026-12-17T15:59:59.000Z',
    })
    expect(filter()).toContain('时间：12-18 至 12-18')
  })

  it('在自定义日历中输入起止时刻后按现场时区输出 RFC 3339', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    vi.setSystemTime(new Date('2026-12-18T12:00:00.000Z'))
    const { onChange } = mountFilter({ zone: 'Asia/Shanghai' })
    fireEvent.mouseDown(screen.getByRole('combobox', { name: '时间' }))
    fireEvent.click(await findOption('自定义范围…'))

    const picker = within(await screen.findByRole('group', { name: '自定义范围…' }))
    // 点一次就是这一天从早到晚
    fireEvent.click(cell('2026-12-18').querySelector('button')!)
    for (const [name, value] of [
      ['开始时间', '08:00:00'],
      ['结束时间', '18:00:00'],
    ]) {
      fireEvent.change(picker.getByLabelText(name), { target: { value } })
      fireEvent.blur(picker.getByLabelText(name))
    }
    fireEvent.click(picker.getByRole('button', { name: '确定' }))

    expect(onChange).toHaveBeenCalledWith({
      range: 'custom',
      from: '2026-12-18T00:00:00.000Z',
      to: '2026-12-18T10:00:00.999999999Z',
    })
  })

  it('未来日期禁用边界按现场时区而非浏览器时区', async () => {
    // 2026-12-17T15:30:00Z：现场上海仍是 2026-12-17，2026-12-18 应禁用
    vi.useFakeTimers({ shouldAdvanceTime: true })
    vi.setSystemTime(new Date('2026-12-17T15:30:00.000Z'))
    mountFilter({ zone: 'Asia/Shanghai' })
    fireEvent.mouseDown(screen.getByRole('combobox', { name: '时间' }))
    fireEvent.click(await findOption('自定义范围…'))
    await screen.findByRole('group', { name: '自定义范围…' })
    expect(cell('2026-12-18').querySelector('button')!.disabled).toBe(true)
    expect(cell('2026-12-17').querySelector('button')!.disabled).toBe(false)
    // “今天”也按现场算
    expect(cell('2026-12-17').hasAttribute('data-today')).toBe(true)
  })
})
