import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { Component as AppsRoutes } from '../../routes'
import { FormNavigation } from '@/kit'

const PERMS = ['deploy.template:read', 'deploy.template:write']

beforeEach(() => {
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

describe('P5-24 G05 应用部署 TemplateEditorPage 基础字段 422 回跳聚焦与保稿', () => {
  it('从步骤页保存收到基础字段 name 422 时切回基础页、标红、聚焦并保留草稿', async () => {
    const writes: unknown[] = []
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Infinity } },
    })
    client.setQueryData(authKeys.navigation('lab'), {
      environmentId: 'lab',
      permissions: PERMS,
      envPermissions: PERMS,
    })
    client.setQueryData(authKeys.me, {
      user: { id: 'operator', username: 'operator', name: '测试员' },
    })
    client.setQueryData(envKeys.list, [
      { id: 'lab', appId: 'app-lab', name: '隔离环境', role: 'operator' },
    ])

    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: string | URL, init?: RequestInit) => {
        const url = new URL(String(input), 'http://localhost')
        const method = (init?.method ?? 'GET').toUpperCase()
        if (method === 'POST') {
          const body =
            init?.body && typeof init.body === 'string' ? JSON.parse(init.body) : undefined
          writes.push({ pathname: url.pathname, body })
          return Response.json(
            {
              error: {
                code: 'VALIDATION_FAILED',
                message: '请求参数校验失败',
                details: {
                  fields: [{ field: 'name', message: '模板名称包含非法字符' }],
                },
              },
            },
            { status: 422 },
          )
        }
        if (url.pathname.endsWith('/deploy/step-types')) {
          return Response.json({
            items: [
              {
                type: 'sleepStep',
                label: '等待',
                category: 'basic',
                available: true,
                deprecated: false,
                requires: [],
              },
            ],
          })
        }
        if (url.pathname.endsWith('/deploy/templates')) return Response.json({ items: [] })
        throw new Error(`unexpected fetch: ${method} ${url.pathname}`)
      }),
    )

    const router = createMemoryRouter(
      [
        {
          path: '/console/env/:env/apps/*',
          element: (
            <FormNavigation>
              <AppsRoutes />
            </FormNavigation>
          ),
        },
      ],
      { initialEntries: ['/console/env/lab/apps/templates/new'] },
    )
    render(
      <TestShell>
        <QueryClientProvider client={client}>
          <RouterProvider router={router} />
        </QueryClientProvider>
      </TestShell>,
    )

    const nameInput = (await screen.findByLabelText('模板名称')) as HTMLInputElement
    fireEvent.change(nameInput, { target: { value: '跨页签保留草稿' } })
    fireEvent.click(screen.getByRole('tab', { name: /步骤/ }))
    expect(screen.queryByLabelText('模板名称')).toBeNull()

    fireEvent.click(screen.getByRole('button', { name: /保存/ }))

    expect(await screen.findByText('模板名称包含非法字符')).toBeTruthy()
    expect(writes).toHaveLength(1)
    const restoredName = (await screen.findByLabelText('模板名称')) as HTMLInputElement
    expect(restoredName.value).toBe('跨页签保留草稿')
    await waitFor(() => {
      expect(restoredName.disabled).toBe(false)
      expect(document.activeElement).toBe(restoredName)
    })
  })

  it('空模板名称在步骤页点保存时切回基础页、显示行内错误、聚焦模板名称且不发请求，步骤公共字段错误支持行内展示与点击定位', async () => {
    const writes: unknown[] = []
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Infinity } },
    })
    client.setQueryData(authKeys.navigation('lab'), {
      environmentId: 'lab',
      permissions: PERMS,
      envPermissions: PERMS,
    })
    client.setQueryData(authKeys.me, {
      user: { id: 'operator', username: 'operator', name: '测试员' },
    })
    client.setQueryData(envKeys.list, [
      { id: 'lab', appId: 'app-lab', name: '隔离环境', role: 'operator' },
    ])

    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: string | URL, init?: RequestInit) => {
        const url = new URL(String(input), 'http://localhost')
        const method = (init?.method ?? 'GET').toUpperCase()
        if (method === 'POST') {
          writes.push({ pathname: url.pathname, body: init?.body })
          return Response.json(
            {
              error: {
                code: 'VALIDATION_FAILED',
                message: '请求参数校验失败',
                details: {
                  fields: [
                    { field: 'steps[0].name', message: '步骤名称不能为空' },
                    { field: 'steps[0].policy.timeoutSeconds', message: '超时超出范围' },
                  ],
                },
              },
            },
            { status: 422 },
          )
        }
        if (url.pathname.endsWith('/deploy/step-types')) {
          return Response.json({
            items: [
              {
                type: 'sleepStep',
                displayName: '延时等待',
                category: 'control',
                available: true,
                deprecated: false,
                requires: [],
                inputFields: [{ key: 'seconds', type: 'integer', required: false }],
              },
              {
                type: 'script',
                displayName: '执行脚本',
                category: 'host',
                targetsHosts: true,
                available: false,
                unavailableReason: '本环境还没有在线的 hiops-agent',
                fixPath: '/console/env/lab/assets/nodes',
                deprecated: false,
                requires: ['host_channel', 'registered_script'],
                inputFields: [
                  { key: 'scriptId', type: 'string', choice: 'source', required: false },
                  { key: 'hosts', type: 'hosts', required: true },
                  { key: 'execUser', type: 'string', required: true },
                ],
              },
              {
                type: 'sendFile',
                displayName: '分发文件',
                category: 'host',
                targetsHosts: true,
                available: false,
                unavailableReason: '本环境还没有在线的 hiops-agent',
                fixPath: '/console/env/lab/assets/nodes',
                deprecated: false,
                requires: ['host_channel'],
                inputFields: [
                  { key: 'repositoryFileId', type: 'string', choice: 'source', required: false },
                  { key: 'targetPath', type: 'string', required: true },
                  { key: 'hosts', type: 'hosts', required: true },
                  { key: 'execUser', type: 'string', required: true },
                ],
              },
            ],
          })
        }
        if (url.pathname.endsWith('/deploy/templates')) return Response.json({ items: [] })
        return Response.json({ items: [] })
      }),
    )

    const router = createMemoryRouter(
      [
        {
          path: '/console/env/:env/apps/*',
          element: (
            <FormNavigation>
              <AppsRoutes />
            </FormNavigation>
          ),
        },
        { path: '/console/env/:env/assets/nodes', element: <div>执行节点配置页</div> },
      ],
      { initialEntries: ['/console/env/lab/apps/templates/new'] },
    )
    render(
      <TestShell>
        <QueryClientProvider client={client}>
          <RouterProvider router={router} />
        </QueryClientProvider>
      </TestShell>,
    )

    await screen.findByLabelText('模板名称')
    fireEvent.click(screen.getByRole('tab', { name: /步骤/ }))
    // 先添加一步，验证不填名称直接保存会切回基础页、行内报错并聚焦模板名称，且零写请求
    fireEvent.click(await screen.findByRole('button', { name: '添加步骤' }))
    // 共享缺条件提示的“去配置”链接不得落入禁用菜单项，点击可直接跳转配置入口
    const goConfigLink = await screen.findByRole('link', { name: '去配置' })
    expect(goConfigLink.getAttribute('href')).toBe('/console/env/lab/assets/nodes')
    expect(goConfigLink.closest('.ant-dropdown-menu-item-disabled')).toBeNull()
    fireEvent.click(await screen.findByText('延时等待'))
    expect(await screen.findByLabelText('步骤名称')).toBeTruthy()

    fireEvent.click(screen.getByRole('button', { name: /保存/ }))
    expect(writes).toHaveLength(0)
    const nameInput = (await screen.findByLabelText('模板名称')) as HTMLInputElement
    expect(await screen.findByText('请填写模板名称', { selector: "[role='alert']" })).toBeTruthy()
    await waitFor(() => expect(document.activeElement).toBe(nameInput))

    // 填写名称后再保存，命中步骤公共字段 422（name / policy.timeoutSeconds）时行内标错且点击跳转链接聚焦对应控件
    fireEvent.change(nameInput, { target: { value: '步骤错误定位模板' } })
    fireEvent.click(screen.getByRole('button', { name: /保存/ }))
    expect(await screen.findByText('步骤名称不能为空', { selector: "[role='alert']" })).toBeTruthy()
    expect(screen.getByText('超时超出范围', { selector: "[role='alert']" })).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: /第 1 步 · name/ }))
    await waitFor(() => expect(document.activeElement).toBe(screen.getByLabelText('步骤名称')))

    // 重新打开步骤库点击“去配置”可触发未保存离开确认并真实导航至节点配置页
    fireEvent.click(screen.getByRole('button', { name: '添加步骤' }))
    fireEvent.click(await screen.findByRole('link', { name: '去配置' }))
    const leaveBtn = await screen.findByRole('button', { name: '离开' })
    fireEvent.click(leaveBtn)
    expect(await screen.findByText('执行节点配置页')).toBeTruthy()
  })
})
