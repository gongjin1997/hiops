import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, expect, it } from 'vitest'

import { ServiceTarget } from '../sections/ServiceTarget'

afterEach(cleanup)

it('服务和目标合在一列，悬停看全；只有一个时不留空位，都没有时写“—”', () => {
  const { rerender, container } = render(<ServiceTarget service="expense-api" target="app-04" />)
  expect(screen.getByTitle('expense-api app-04')).toBeTruthy()
  rerender(<ServiceTarget target="app-04" />)
  expect(screen.getByTitle('app-04').children).toHaveLength(1)
  rerender(<ServiceTarget service="" />)
  expect(container.textContent).toBe('—')
})
