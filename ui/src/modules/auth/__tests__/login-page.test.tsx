import { screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, it } from 'vitest'
import { router } from '@/app/router'
import { fail, makeMe, openApp } from '@/test/platform'
import { backTo } from '../login-page'

it('第一次登录直接改密码，不用再输一遍初始密码，改完就进去', async () => {
  let me: unknown = fail(401, '请先登录')
  const calls = await openApp('/login', {
    '/me': () => me,
    '/meta': { site: '某客户', version: '1', passwordFile: '/opt/hiops/data/initial-password' },
    'POST /login': { username: 'admin', mustChange: true },
    'POST /me/password': () => {
      me = makeMe('admin')
      return {}
    },
  })
  const user = userEvent.setup()
  expect(await screen.findByText('/opt/hiops/data/initial-password')).toBeInTheDocument()
  expect(screen.getByText('某客户')).toBeInTheDocument()
  await user.type(screen.getByLabelText('用户名'), 'admin')
  await user.type(screen.getByLabelText('密码'), 'initial-1')
  await user.click(screen.getByRole('button', { name: '登录' }))
  expect(await screen.findByRole('heading', { name: '设置新密码' })).toBeInTheDocument()

  const save = screen.getByRole('button', { name: '保存并进入' })
  await user.type(screen.getByLabelText('新密码'), 'short')
  await user.type(screen.getByLabelText('再输一遍'), 'short')
  await user.click(save)
  expect(await screen.findByText('新密码不到 6 位')).toBeInTheDocument()
  await user.clear(screen.getByLabelText('新密码'))
  await user.type(screen.getByLabelText('新密码'), 'Longer-pass-1')
  await user.clear(screen.getByLabelText('再输一遍'))
  await user.type(screen.getByLabelText('再输一遍'), 'Longer-pass-1')
  await user.click(save)
  await waitFor(() => expect(router.state.location.pathname).toBe('/installs'))
  expect(calls.at(-1)).toEqual({
    method: 'POST',
    url: '/me/password',
    body: { old: 'initial-1', password: 'Longer-pass-1' },
  })
})

it('只回到本站的地址', () => {
  expect(backTo('/hosts')).toBe('/hosts')
  for (const bad of [
    undefined,
    '',
    '//evil.example',
    '/\\evil.example',
    'https://evil.example',
    '/login?redirect=/x',
  ])
    expect(backTo(bad)).toBe('/installs')
})
