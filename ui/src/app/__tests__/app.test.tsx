import { screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, it, vi } from 'vitest'
import { router } from '@/app/router'
import { fail, makeHost, makeMe, openApp } from '@/test/platform'

it('没登录先去登录页，密码不对说原因，登录后回到原来要去的页面', async () => {
  let me: unknown = fail(401, '请先登录')
  const calls = await openApp('/hosts?keyword=db', {
    '/me': () => me,
    '/meta': { site: '某客户', version: '1' },
    'POST /login': (v: { password: string }) => {
      if (v.password !== 'right') return fail(401, '用户名或密码不对')
      me = makeMe()
      return {}
    },
    '/hosts?env=e1': [makeHost('h1', { name: 'db-1' }), makeHost('h2')],
  })
  const user = userEvent.setup()
  await user.type(await screen.findByLabelText('用户名'), 'wang')
  await user.type(screen.getByLabelText('密码'), 'wrong')
  await user.click(screen.getByRole('button', { name: '登录' }))
  expect(await screen.findByText('用户名或密码不对')).toBeInTheDocument()
  await user.clear(screen.getByLabelText('密码'))
  await user.type(screen.getByLabelText('密码'), 'right')
  await user.click(screen.getByRole('button', { name: '登录' }))
  expect(await screen.findByText('db-1')).toBeInTheDocument()
  expect(screen.queryByText('node-2')).toBeNull()
  expect(calls.map((c) => c.url)).toEqual(['/login', '/login'])
})

it('还没改初始密码的，登录了也先去改密码', async () => {
  const me = makeMe()
  await openApp('/installs', {}, { ...me, user: { ...me.user, mustChange: true } })
  await waitFor(() => expect(router.state.location.pathname).toBe('/login'))
})

it('用着用着登录过期：回登录页，记着刚才在哪', async () => {
  let gone = false
  await openApp('/hosts', { '/events?before=0': () => (gone ? fail(401, '请先登录') : []) })
  await screen.findByText('还没有接入机器')
  gone = true
  await userEvent.click(screen.getByRole('link', { name: '操作记录' }))
  await waitFor(() => expect(router.state.location.pathname).toBe('/login'))
  expect(router.state.location.search).toEqual({ redirect: '/events' })
})

it('菜单按角色显示，没权限的页面说清楚', async () => {
  await openApp('/settings', {}, makeMe('operator'))
  expect(await screen.findByText('没有访问权限')).toBeInTheDocument()
  expect(screen.getByRole('link', { name: '安装部署' })).toBeInTheDocument()
  expect(screen.queryByRole('link', { name: '系统设置' })).toBeNull()
})

it('页面出错时给中文说明，菜单还能用', async () => {
  vi.spyOn(console, 'error').mockImplementation(() => {})
  await openApp('/hosts', { '/hosts?env=e1': [{ id: '坏数据' }] })
  expect(await screen.findByText('页面出错了')).toBeInTheDocument()
  await userEvent.click(screen.getByRole('link', { name: '操作记录' }))
  expect(await screen.findByRole('heading', { name: '操作记录' })).toBeInTheDocument()
  expect(screen.queryByText('页面出错了')).toBeNull()
  vi.restoreAllMocks()
})

it('按名称搜：找得到安装和机器', async () => {
  await openApp('/events', { '/hosts?env=e1': [makeHost('h7', { name: 'db-main' })] })
  await screen.findByRole('heading', { name: '操作记录' })
  await userEvent.keyboard('{Control>}k{/Control}')
  await userEvent.type(await screen.findByPlaceholderText('搜安装、机器、页面'), 'db-m')
  expect(await screen.findByRole('option', { name: /db-main/ })).toBeInTheDocument()
})
