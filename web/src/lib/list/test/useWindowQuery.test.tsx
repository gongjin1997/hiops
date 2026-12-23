import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { createMemoryRouter, RouterProvider, useLocation } from '@/lib/router'
import { afterEach, expect, it } from 'vitest'
import { useWindowQuery } from '..'

function Harness({ relative }: { relative: boolean }) {
  const location = useLocation()
  const change = useWindowQuery(relative)
  return (
    <div>
      <output data-testid="search">{location.search}</output>
      <button
        type="button"
        onClick={() =>
          change(
            { before: 'cur-2', from: '2026-12-17T00:00:00Z', to: '2026-12-18T00:00:00Z' },
            true,
          )
        }
      >
        page
      </button>
      <button type="button" onClick={() => change({ outcome: 'fail' })}>
        filter
      </button>
      <button type="button" onClick={() => change({})}>
        first
      </button>
    </div>
  )
}

function mount(initial: string, relative: boolean) {
  const router = createMemoryRouter([{ path: '/list', element: <Harness relative={relative} /> }], {
    initialEntries: [initial],
  })
  render(<RouterProvider router={router} />)
  return () => new URLSearchParams(screen.getByTestId('search').textContent ?? '')
}

afterEach(() => cleanup())

it('相对时段翻页冻结起止并写入游标，切筛选或回第一页清游标并释放冻结起止', () => {
  const params = mount('/list?range=7d', true)
  fireEvent.click(screen.getByText('page'))
  expect(Object.fromEntries(params())).toEqual({
    range: '7d',
    before: 'cur-2',
    from: '2026-12-17T00:00:00Z',
    to: '2026-12-18T00:00:00Z',
  })

  fireEvent.click(screen.getByText('filter'))
  expect(Object.fromEntries(params())).toEqual({
    range: '7d',
    outcome: 'fail',
  })

  fireEvent.click(screen.getByText('page'))
  fireEvent.click(screen.getByText('first'))
  expect(Object.fromEntries(params())).toEqual({
    range: '7d',
    outcome: 'fail',
  })
})

it('自定义时段切筛选仅清游标和页码，保留显式起止时间', () => {
  const params = mount(
    '/list?range=custom&from=2026-12-01T00:00:00Z&to=2026-12-10T00:00:00Z&before=cur-1&page=3',
    false,
  )
  fireEvent.click(screen.getByText('filter'))
  expect(Object.fromEntries(params())).toEqual({
    range: 'custom',
    from: '2026-12-01T00:00:00Z',
    to: '2026-12-10T00:00:00Z',
    outcome: 'fail',
  })
})
