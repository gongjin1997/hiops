import { readFileSync } from 'node:fs'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'

import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, expect, it } from 'vitest'
import type { NavNode } from '@/lib/auth'
import { allPages, type NavPage } from '../nav'
import { TestShell } from '@/testing/shell'
import { quickReleasePermissions } from '@/lib/env/sections'
import { SearchPalette, recentPages, recordVisit } from '../shell/SearchPalette'
import { Sidebar, visibleNav } from '../shell/Sidebar'

const node = (
  key: string,
  children?: NavNode[],
  scope: NavNode['scope'] = 'environment',
): NavNode => ({ key, name: key, defaultName: key, showOrder: 10, path: '', scope, children })
const root = node('ops', [node('ops.scripts'), node('ops.command')])
const read = new Set(['ops.record:read'])
const operator = new Set([...read, 'ops.command:execute'])
const page = (key: string): NavPage => allPages().find((p) => p.key === key)!

afterEach(() => {
  cleanup()
  localStorage.clear()
})

it('导航和当前权限同时匹配才列入口，不补回停用菜单', () => {
  expect(visibleNav(undefined, operator)).toEqual([])
  expect(visibleNav([], operator)).toEqual([])
  expect(visibleNav([root], new Set())).toEqual([])
  expect(visibleNav([node('other', [node('ops.scripts')])], read)).toEqual([])
  expect(visibleNav([node('ops', root.children, 'platform')], read)).toEqual([])
  expect(visibleNav([root], read)[0].children.map((c) => c.item.key)).toEqual(['ops.scripts'])
  expect(visibleNav([node('ops', [node('ops.scripts')])], operator)[0].children).toHaveLength(1)
})

it('沿实际菜单顺序、改名和平台分区，未取得环境权限不显示总览', () => {
  const cmd = { ...node('ops.command'), name: '命令作业', showOrder: 2 }
  const groups = visibleNav([node('ops', [node('ops.scripts'), cmd])], operator)
  expect(groups[0].children.map((c) => c.label)).toEqual(['命令作业', 'ops.scripts'])
  const platform = node('system', [node('system.environments', [], 'platform')], 'platform')
  const visible = visibleNav([node('overview'), platform], new Set(['system.environment:read']))
  expect(visible.map((g) => g.group.key)).toEqual(['admin'])
})

it('最近访问按身份、环境和可见入口筛选后再取五条，丢弃旧格式', () => {
  localStorage.setItem(
    'hiops.pref.recentVisits',
    JSON.stringify([{ path: '/console/env/a/ops/scripts', label: '旧记录', at: 1 }]),
  )
  const allowed = [page('ops.scripts'), page('admin.environments')]
  expect(recentPages('me', 'a', allowed)).toEqual([])
  const put = (path: string, env = 'a') => recordVisit({ owner: 'me', env, path, label: path })
  for (let i = 0; i < 6; i++) put('/console/env/a/ops/scripts?p=' + i)
  put('/console/admin/environments')
  put('/console/env/b/ops/scripts', 'b')
  put('/console/env/b/ops/scripts?wrong')
  for (let i = 0; i < 6; i++) put('/console/env/a/ops/commands?p=' + i)
  const actual = recentPages('me', 'a', allowed)
  expect(actual).toHaveLength(5)
  expect(actual[0].path).toBe('/console/admin/environments')
  expect(actual[4].path).toBe('/console/env/a/ops/scripts?p=2')
  expect(recentPages('other', 'a', allowed)).toEqual([])
  expect(recentPages('me', 'b', allowed).map((r) => r.path)).toEqual(['/console/env/b/ops/scripts'])
  expect(recentPages('me', 'a', [])).toEqual([])
})

it('全站可聚焦的元素都有看得见的焦点环，外壳里自己画焦点环的也写了 focus-visible', () => {
  const css = readFileSync('src/styles/globals.css', 'utf8')
  expect(css).toMatch(/:focus-visible\s*\{[^}]*(outline|ring)/)
  // 去掉默认轮廓的地方必须同时给出替代的焦点样式；用 aria-activedescendant 的列表由高亮的当前项表示焦点
  for (const file of ['Sidebar', 'Topbar', 'TabBar', 'UserMenu', 'HelpMenu', 'EnvSwitcher']) {
    const source = readFileSync(`src/app/shell/${file}.tsx`, 'utf8')
    for (const tag of source
      .split(/<(?=[a-zA-Z])/)
      .filter(
        (t) => t.includes('focus-visible:outline-none') && !t.includes('aria-activedescendant'),
      )) {
      expect(tag, file).toMatch(/focus-visible:(ring|bg|border)/)
    }
  }
})

it('折叠侧栏支持纯键盘进入浮层子链、方向键选择、Esc 回焦与无焦点陷阱离开', async () => {
  const delivery = {
    ...node('delivery', [
      { ...node('delivery.projects'), name: '交付工程', showOrder: 10 },
      { ...node('delivery.versions'), name: '产品版本', showOrder: 20 },
    ]),
    name: '交付管理',
    showOrder: 20,
  }
  const ops = {
    ...node('ops', [
      { ...node('ops.records'), name: '执行记录', showOrder: 10 },
      { ...node('ops.command'), name: '命令执行', showOrder: 20 },
    ]),
    name: '运维作业',
    showOrder: 30,
  }
  // 只给 delivery.project:read 与 ops.record:read（不给 ops.command:execute，验证权限过滤仍生效）
  const perms = new Set(['delivery.project:read', 'ops.record:read'])
  const router = createMemoryRouter(
    [
      {
        path: '*',
        element: (
          <div>
            <Sidebar
              env="main"
              collapsed
              navItems={[{ ...node('overview'), name: '运维总览' }, delivery, ops]}
              permissions={perms}
            />
            <main id="hi-main">
              <button type="button">主区按钮</button>
            </main>
          </div>
        ),
      },
    ],
    { initialEntries: ['/console/env/main/home'] },
  )
  render(<RouterProvider router={router} />)

  // 折叠态无子项的一级链接也带可访问名称
  expect(screen.getByRole('link', { name: '运维总览' })).toBeTruthy()

  // 1. 聚焦“交付管理”图标按钮 -> 打开浮层；按 Tab 进入首个子链“交付工程”
  const deliveryBtn = screen.getByRole('button', { name: '交付管理' })
  const opsBtn = screen.getByRole('button', { name: '运维作业' })
  fireEvent.focus(deliveryBtn)
  expect(deliveryBtn.getAttribute('aria-expanded')).toBe('true')
  const projectsLink = await screen.findByRole('link', { name: '交付工程' })
  const versionLink = screen.getByRole('link', { name: '产品版本' })

  fireEvent.keyDown(deliveryBtn, { key: 'Tab' })
  expect(document.activeElement).toBe(projectsLink)

  // 2. 浮层内方向键移动
  fireEvent.keyDown(projectsLink, { key: 'ArrowDown' })
  expect(document.activeElement).toBe(versionLink)
  fireEvent.keyDown(versionLink, { key: 'ArrowUp' })
  expect(document.activeElement).toBe(projectsLink)

  // 3. 按 Esc 收起浮层并回焦到“交付管理”触发器，且不立即重新弹出
  fireEvent.keyDown(projectsLink, { key: 'Escape' })
  expect(document.activeElement).toBe(deliveryBtn)
  expect(deliveryBtn.getAttribute('aria-expanded')).toBe('false')

  // 4. 关闭状态下按 Tab 不拦截（无焦点陷阱）；按 ArrowRight 重新展开并聚焦首项
  const tabEvent = new KeyboardEvent('keydown', { key: 'Tab', bubbles: true, cancelable: true })
  deliveryBtn.dispatchEvent(tabEvent)
  expect(tabEvent.defaultPrevented).toBe(false)

  fireEvent.keyDown(deliveryBtn, { key: 'ArrowRight' })
  await waitFor(() => expect(deliveryBtn.getAttribute('aria-expanded')).toBe('true'))
  const projectsAgain = await screen.findByRole('link', { name: '交付工程' })
  await waitFor(() => expect(document.activeElement).toBe(projectsAgain))

  // 5. Shift+Tab 从首项退回触发器并收起
  fireEvent.keyDown(projectsAgain, { key: 'Tab', shiftKey: true })
  expect(document.activeElement).toBe(deliveryBtn)
  expect(deliveryBtn.getAttribute('aria-expanded')).toBe('false')

  // 6. 从末项按 Tab 正常离开当前浮层并切往下一个侧栏项“运维作业”
  fireEvent.keyDown(deliveryBtn, { key: 'Enter' })
  const versionAgain = await screen.findByRole('link', { name: '产品版本' })
  versionAgain.focus()
  fireEvent.keyDown(versionAgain, { key: 'Tab' })
  expect(document.activeElement).toBe(opsBtn)

  // 7. “运维作业”只列出有权的“执行记录”（不含无权的“命令执行”），末项按 Tab 离开侧栏进入主区按钮
  expect(opsBtn.getAttribute('aria-expanded')).toBe('true')
  const runsLink = await screen.findByRole('link', { name: '执行记录' })
  expect(screen.queryByRole('link', { name: '命令执行' })).toBeNull()
  fireEvent.keyDown(opsBtn, { key: 'Tab' })
  expect(document.activeElement).toBe(runsLink)
  fireEvent.keyDown(runsLink, { key: 'Tab' })
  expect(document.activeElement).toBe(screen.getByRole('button', { name: '主区按钮' }))

  // 8. 点击浮层子链正常导航并收起浮层
  fireEvent.focus(deliveryBtn)
  const target = await screen.findByRole('link', { name: '产品版本' })
  fireEvent.click(target)
  await waitFor(() =>
    expect(router.state.location.pathname).toBe('/console/env/main/delivery/versions'),
  )
  expect(deliveryBtn.getAttribute('aria-expanded')).toBe('false')
})

const deliverPages = ['delivery.projects', 'apps.templates', 'apps.records', 'apps.workflows'].map(
  page,
)
function openPalette(perms: string[], pages = deliverPages) {
  const router = createMemoryRouter(
    [
      {
        path: '*',
        element: (
          <TestShell>
            <SearchPalette
              owner="me"
              open
              onClose={() => {}}
              env="lab"
              pages={pages}
              permissions={new Set(perms)}
            />
          </TestShell>
        ),
      },
    ],
    { initialEntries: ['/console/env/lab/home'] },
  )
  render(<RouterProvider router={router} />)
  return router
}
it.each([
  ['jar', '产品版本', 'delivery/versions'],
  ['JAR部署', '产品版本', 'delivery/versions'],
  ['jar 部署', '产品版本', 'delivery/versions'],
  ['容器化部署', '产品版本', 'delivery/versions'],
  ['安装数据库', '模板管理', 'apps/templates'],
  ['安装消息队列', '模板管理', 'apps/templates'],
  ['搭建 k8s', '模板管理', 'apps/templates'],
  ['搭建K8s', '模板管理', 'apps/templates'],
  ['接入主机', '主机资产', 'assets/hosts'],
])('按业务关键词 %s 定位当前页面 %s', async (term, name, target) => {
  const router = openPalette([], allPages())
  const input = await screen.findByRole('combobox')
  fireEvent.change(input, { target: { value: term } })
  const result = screen.getByRole('option')
  expect(result.textContent).toContain(name)
  expect(result.textContent?.toLowerCase().replaceAll(' ', '')).toContain(
    term.toLowerCase().replaceAll(' ', ''),
  )
  expect(result.textContent).not.toContain('原名')
  fireEvent.keyDown(input, { key: 'Enter' })
  await waitFor(() => expect(router.state.location.pathname).toBe('/console/env/lab/' + target))
})

it.each([
  ['新建模板', 'apps/templates/new'],
  ['新建工程', 'delivery/projects/new'],
  ['新建部署', 'apps/records/new'],
  ['组合模板', 'apps/templates/groups'],
  ['基础软件', 'apps/templates/software'],
  ['Redis', 'apps/templates/software'],
  ['PostgreSQL', 'apps/templates/software'],
  ['MySQL', 'apps/templates/software'],
  ['MariaDB', 'apps/templates/software'],
  ['ClickHouse', 'apps/templates/software'],
  ['kubeadm', 'apps/templates/software'],
  ['K8s 安装', 'apps/templates/software'],
  ['RabbitMQ', 'apps/templates/software'],
  ['步骤组件', 'apps/templates/components'],
  ['定时任务', 'apps/workflows/schedules'],
  ['快速发布', 'apps/records?publish=1'],
])('直接搜索 %s 打开任务的表单或页签', async (term, target) => {
  const router = openPalette([
    'deploy.stack:execute',
    'deploy.template:write',
    'deploy.template:read',
    'delivery.project:write',
    ...quickReleasePermissions,
  ])
  const input = await screen.findByRole('combobox')
  fireEvent.change(input, { target: { value: term } })
  expect(screen.getAllByRole('option')).toHaveLength(1)
  fireEvent.keyDown(input, { key: 'Enter' })
  await waitFor(() =>
    expect(router.state.location.pathname + router.state.location.search).toBe(
      '/console/env/lab/' + target,
    ),
  )
})
it('最近访问和快捷操作同时检查菜单及当前权限', async () => {
  const path = '/console/env/lab/apps/records?q=x&publish=1'
  recordVisit({ owner: 'me', env: 'lab', path, label: '快速发布' })
  const permitted = new Set(quickReleasePermissions)
  expect(recentPages('me', 'lab', deliverPages, permitted).map((p) => p.path)).toEqual([path])
  expect(recentPages('me', 'lab', deliverPages, new Set(['release.release:execute']))).toEqual([])
  expect(recentPages('me', 'lab', [page('apps.templates')], permitted)).toEqual([])
  openPalette(['release.release:execute', 'deploy.template:write'], [page('apps.records')])
  const input = await screen.findByRole('combobox')
  for (const term of ['快速发布', '新建模板', '组合模板', '新建部署', 'JAR', '安装数据库']) {
    fireEvent.change(input, { target: { value: term } })
    expect(screen.queryByRole('option')).toBeNull()
  }
})
