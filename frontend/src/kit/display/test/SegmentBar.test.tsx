import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'

import { SegmentBar } from '@/kit'

const parts = [
  { key: 'ok', tone: 'success' as const, label: '成功', count: 7 },
  { key: 'bad', tone: 'error' as const, label: '失败', count: 1 },
]
afterEach(cleanup)

it('不能筛的图例只是文字', () => {
  render(<SegmentBar parts={parts} />)
  expect(screen.queryByRole('button')).toBeNull()
})

it('图例当筛选用：点一段只看这一段，再点一次看全部', () => {
  const pick = vi.fn()
  const { rerender } = render(<SegmentBar parts={parts} onSelect={pick} />)
  fireEvent.click(screen.getByRole('button', { name: /失败/ }))
  expect(pick).toHaveBeenLastCalledWith('bad')
  rerender(<SegmentBar parts={parts} selected="bad" onSelect={pick} />)
  const bad = screen.getByRole('button', { name: /失败/ })
  expect(bad.getAttribute('aria-pressed')).toBe('true')
  fireEvent.click(bad)
  expect(pick).toHaveBeenLastCalledWith(undefined)
})
