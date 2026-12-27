import { act, cleanup, render } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { Duration } from '../text'

afterEach(() => {
  cleanup()
  vi.useRealTimers()
  vi.restoreAllMocks()
})

it('正在运行的各行只占用一个时钟，转到后台时暂停，恢复后按实际时间补齐', () => {
  vi.useFakeTimers()
  vi.setSystemTime(new Date('2026-05-04T04:01:30Z'))
  const hidden = vi.spyOn(document, 'hidden', 'get').mockReturnValue(false)
  const before = vi.getTimerCount()
  const { container, rerender, unmount } = render(
    <>
      <Duration since="2026-05-04T04:01:00Z" />
      <Duration since="2026-05-04T04:01:29Z" />
    </>,
  )
  expect(vi.getTimerCount()).toBe(before + 1)
  const rows = () => Array.from(container.children, (el) => el.textContent)
  expect(rows()).toEqual(['30 秒', '1 秒'])
  act(() => {
    vi.advanceTimersByTime(1000)
  })
  expect(rows()).toEqual(['31 秒', '2 秒'])
  hidden.mockReturnValue(true)
  act(() => {
    document.dispatchEvent(new Event('visibilitychange'))
  })
  expect(vi.getTimerCount()).toBe(before)
  act(() => {
    vi.advanceTimersByTime(61000)
  })
  expect(rows()).toEqual(['31 秒', '2 秒'])
  hidden.mockReturnValue(false)
  act(() => {
    document.dispatchEvent(new Event('visibilitychange'))
  })
  expect(rows()).toEqual(['1 分 32 秒', '1 分 3 秒'])
  rerender(<Duration seconds={0} />)
  expect(vi.getTimerCount()).toBe(before)
  act(() => {
    vi.advanceTimersByTime(10000)
  })
  expect(rows()).toEqual(['0 秒'])
  rerender(<Duration since="2026-05-04T04:01:29Z" />)
  expect(vi.getTimerCount()).toBe(before + 1)
  unmount()
  expect(vi.getTimerCount()).toBe(before)
})
