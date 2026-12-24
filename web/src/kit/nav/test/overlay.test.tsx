import { act, cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, expect, it } from 'vitest'
import {
  createMemoryRouter,
  RouterProvider,
  Route,
  Routes,
  useLocation,
  useSearchParams,
} from '@/lib/router'
import { useCloseOverlay, useOpenOverlay, useOverlayBackground } from '@/kit'

afterEach(cleanup)

function List() {
  const open = useOpenOverlay()
  const [sp] = useSearchParams()
  return (
    <section aria-label="列表">
      <span>筛选：{sp.get('q') ?? '无'}</span>
      <button onClick={() => open('/items/1/edit')}>编辑</button>
    </section>
  )
}

function Detail() {
  return <section aria-label="详情">详情</section>
}

function Dialog() {
  const close = useCloseOverlay('/items/1')
  return (
    <div role="dialog" aria-label="编辑">
      <button onClick={close}>关闭</button>
    </div>
  )
}

// 与业务模块的路由表同一写法：有来处时主路由按来处匹配，盖层另起一组路由
function Module() {
  const location = useLocation()
  const background = useOverlayBackground()
  return (
    <>
      <Routes location={background ?? location}>
        <Route path="items" element={<List />} />
        <Route path="items/:id" element={<Detail />} />
        <Route
          path="items/:id/edit"
          element={
            <>
              <Detail />
              <Dialog />
            </>
          }
        />
      </Routes>
      {background && (
        <Routes>
          <Route path="items/:id/edit" element={<Dialog />} />
        </Routes>
      )}
    </>
  )
}

function mount(entry: string) {
  const router = createMemoryRouter([{ path: '/*', element: <Module /> }], {
    initialEntries: [entry],
  })
  render(<RouterProvider router={router} />)
  return router
}

it('从页面上打开：下面还是来处的页面，关闭后退回来处，筛选不丢', async () => {
  const router = mount('/items?q=app')
  fireEvent.click(screen.getByRole('button', { name: '编辑' }))
  expect(router.state.location.pathname).toBe('/items/1/edit')
  expect(screen.getByRole('dialog', { name: '编辑' })).toBeTruthy()
  // 盖层下面仍是列表，列表读到的仍是来处的查询参数
  expect(screen.getByRole('region', { name: '列表' })).toBeTruthy()
  expect(screen.getByText('筛选：app')).toBeTruthy()
  expect(screen.queryByRole('region', { name: '详情' })).toBeNull()

  await act(async () => fireEvent.click(screen.getByRole('button', { name: '关闭' })))
  expect(router.state.historyAction).toBe('POP')
  expect(router.state.location.pathname).toBe('/items')
  expect(router.state.location.search).toBe('?q=app')
  expect(screen.queryByRole('dialog')).toBeNull()
})

it('浏览器后退也能关闭盖层', async () => {
  const router = mount('/items?q=app')
  fireEvent.click(screen.getByRole('button', { name: '编辑' }))
  await act(() => router.navigate(-1))
  expect(router.state.location.pathname).toBe('/items')
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(screen.getByText('筛选：app')).toBeTruthy()
})

it('直接打开地址：下面是默认的那一页，关闭时换成那一页，不后退出应用', async () => {
  const router = mount('/items/1/edit')
  expect(screen.getByRole('region', { name: '详情' })).toBeTruthy()
  expect(screen.getByRole('dialog', { name: '编辑' })).toBeTruthy()

  await act(async () => fireEvent.click(screen.getByRole('button', { name: '关闭' })))
  expect(router.state.historyAction).toBe('REPLACE')
  expect(router.state.location.pathname).toBe('/items/1')
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(screen.getByRole('region', { name: '详情' })).toBeTruthy()
})
