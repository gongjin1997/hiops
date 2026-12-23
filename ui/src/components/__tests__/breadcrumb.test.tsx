import {
  RouterProvider,
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
} from '@tanstack/react-router'
import { screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it } from 'vitest'
import { Breadcrumb, type BreadcrumbItem } from '@/components/ui/breadcrumb'
import { renderUI } from '@/test/utils'

const items: BreadcrumbItem[] = [
  {
    title: '资产',
    menu: [
      { title: '主机', to: '/hosts', current: true },
      { title: '申请主机', to: '/host-apply' },
    ],
  },
  { title: '主机', to: '/hosts' },
  { title: 'web-prod-01' },
]

function setup() {
  const root = createRootRoute({ component: () => <Breadcrumb items={items} /> })
  const routes = ['/hosts/1', '/hosts', '/host-apply'].map((path) =>
    createRoute({ getParentRoute: () => root, path }),
  )
  const router = createRouter({
    routeTree: root.addChildren(routes),
    history: createMemoryHistory({ initialEntries: ['/hosts/1'] }),
  })
  renderUI(<RouterProvider router={router} />)
  return router
}

describe('Breadcrumb 菜单', () => {
  it('分组那一级点开列出下面的页面，当前页打勾，点了跳过去', async () => {
    const user = userEvent.setup()
    const router = setup()
    const group = await screen.findByRole('button', { name: '资产' })
    await user.click(group)
    const menu = await screen.findByRole('menu')
    const current = screen.getByRole('menuitem', { name: /主机/, current: 'page' })
    expect(current).toBeInTheDocument()
    expect(menu).toHaveTextContent('申请主机')
    await user.click(screen.getByRole('menuitem', { name: '申请主机' }))
    await waitFor(() => expect(router.state.location.pathname).toBe('/host-apply'))
  })

  it('列表那一级可以点回去，最后一级只显示', async () => {
    const user = userEvent.setup()
    const router = setup()
    await user.click(await screen.findByRole('link', { name: '主机' }))
    await waitFor(() => expect(router.state.location.pathname).toBe('/hosts'))
    expect(screen.getByText('web-prod-01')).toHaveAttribute('aria-current', 'page')
  })
})
