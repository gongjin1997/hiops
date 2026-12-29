import { screen, waitFor } from '@testing-library/react'
import { expect, it } from 'vitest'
import { msg } from '@/i18n'
import { pageGuard } from '@/kit'
import { Route, Routes } from '@/lib/router'
import { mountEnv } from '@/testing/env'

const read = pageGuard('delivery.project:read')
const write = pageGuard('delivery.project:write')

function Projects() {
  return (
    <Routes>
      <Route path="projects" element={read(<p>工程列表</p>)} />
      <Route path="projects/new" element={write(<p>新建工程</p>)} />
      <Route path="projects/:id" element={read(<p>工程详情</p>)} />
    </Routes>
  )
}

it.each([
  ['projects', '工程列表'],
  ['projects/one', '工程详情'],
])('同一权限保护 %s，授权变化不必重新导航', async (path, title) => {
  const { grant } = mountEnv({ page: Projects, at: 'delivery/' + path, perms: [] })
  expect(await screen.findByText(msg.shell.states.forbiddenPageTitle)).toBeTruthy()
  expect(screen.queryByText(title)).toBeNull()
  grant(['delivery.project:read'])
  expect(await screen.findByText(title)).toBeTruthy()
  grant([])
  await waitFor(() => expect(screen.queryByText(title)).toBeNull())
  expect(screen.getByText(msg.shell.states.forbiddenPageTitle)).toBeTruthy()
})

it('新建地址按写权限检查，不能被可读的详情页匹配', async () => {
  const { grant } = mountEnv({
    page: Projects,
    at: 'delivery/projects/new',
    perms: ['delivery.project:read'],
  })
  expect(await screen.findByText(msg.shell.states.forbiddenPageTitle)).toBeTruthy()
  expect(screen.queryByText('新建工程')).toBeNull()
  expect(screen.queryByText('工程详情')).toBeNull()
  grant(['delivery.project:write'])
  expect(await screen.findByText('新建工程')).toBeTruthy()
})
