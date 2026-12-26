// G02/P6-08 F2 回归测试：内置主机步骤可用说明、权限门控导航、版本提示及建栈 422 引导（不回显原始服务端文本、不自动登记）。
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryRouter, RouterProvider } from '@/lib/router'

import { TestShell } from '@/testing/shell'
import { msg } from '@/i18n'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { ConfirmProvider } from '@/kit'
import { StackCreatePage } from '../../pages/StackCreatePage'
import { StepOrchestrator } from '../../sections/StepOrchestrator'
import { HostActionNotice } from '../RegistrationGuidance'
import O from '../messages.json'

const copyFileDescriptor = {
  type: 'copyFile',
  displayName: '复制文件',
  category: 'host',
  targetsHosts: true,
  available: true,
  requires: ['host_channel', 'registered_script'],
  inputFields: [
    { key: 'hosts', type: 'hosts', required: true },
    { key: 'execUser', type: 'string', required: true },
    {
      key: 'fileParams',
      type: 'array',
      required: true,
      fields: [
        { key: 'srcPath', type: 'string', required: true },
        { key: 'destPath', type: 'string', required: true },
      ],
    },
  ],
}

function renderNotice(permissions: string[], type: 'info' | 'error' = 'info', version?: string) {
  const router = createMemoryRouter(
    [
      {
        path: '/test',
        element: (
          <HostActionNotice
            env="lab"
            permissions={permissions}
            type={type}
            title={type === 'error' ? O.notAccepted : undefined}
            body={type === 'error' ? O.notAcceptedGuide : O.agent}
            version={version}
          />
        ),
      },
    ],
    { initialEntries: ['/test'] },
  )
  return render(<RouterProvider router={router} />)
}

function mountStackCreate(permissions: string[]) {
  const requests: { method: string; path: string }[] = []
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: string, init?: RequestInit) => {
      const url = new URL(input, 'http://localhost')
      const method = init?.method ?? 'GET'
      requests.push({ method, path: url.pathname })
      if (url.pathname.endsWith('/deploy/step-types')) {
        return Response.json({ items: [copyFileDescriptor] })
      }
      if (url.pathname.endsWith('/deploy/templates/tpl-1/versions')) {
        return Response.json({
          projectId: 'lab',
          appId: 'app-lab',
          templateId: 'tpl-1',
          currentVersion: '1.2.0',
          revision: 'rev-1',
          items: [{ version: '1.2.0', revision: 'rev-1', current: true, stepCount: 1 }],
        })
      }
      if (url.pathname.endsWith('/deploy/templates/tpl-1/versions/1.2.0')) {
        return Response.json({
          id: 'tpl-1',
          projectId: 'lab',
          appId: 'app-lab',
          name: '内置复制模板',
          version: '1.2.0',
          revision: 'rev-1',
          parameters: [],
          steps: [
            {
              key: 's1',
              name: '复制配置',
              type: 'copyFile',
              config: {
                hosts: ['node-1'],
                execUser: 'runner',
                fileParams: [{ srcPath: '/srv/a', destPath: '/srv/b' }],
              },
            },
          ],
        })
      }
      if (url.pathname.endsWith('/deploy/stacks') && method === 'POST') {
        return Response.json(
          {
            error: {
              code: 'VALIDATION_FAILED',
              message: 'SECRET_INTERNAL_MSG 请核对当前应用的唯一签名脚本登记',
              details: {
                fields: [{ field: 'steps[0].config.hosts', message: 'SECRET_INTERNAL_MSG' }],
              },
            },
          },
          { status: 422 },
        )
      }
      return Response.json({ items: [] })
    }),
  )

  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(authKeys.me, {
    user: { id: 'u1', name: '实施员', username: 'ops', isAdmin: false, subjectType: 'user' },
    platformPermissions: [],
    envPermissions: permissions,
  })
  client.setQueryData(envKeys.list, [
    {
      id: 'lab',
      appId: 'app-lab',
      name: '实施验证',
      class: 'staging',
      role: 'operator',
      selected: true,
    },
  ])
  client.setQueryData(authKeys.navigation('lab'), {
    environmentId: 'lab',
    items: [],
    permissions,
    envPermissions: permissions,
    platformPermissions: [],
  })
  const router = createMemoryRouter(
    [
      { path: '/console/env/:env/apps/stacks/new', element: <StackCreatePage /> },
      { path: '/console/env/:env/ops/scripts', element: <div>脚本仓库页</div> },
      { path: '/console/env/:env/assets/nodes', element: <div>执行节点页</div> },
    ],
    { initialEntries: ['/console/env/lab/apps/stacks/new?templateId=tpl-1&templateVersion=1.2.0'] },
  )

  return {
    requests,
    ...render(
      <TestShell>
        <QueryClientProvider client={client}>
          <ConfirmProvider>
            <RouterProvider router={router} />
          </ConfirmProvider>
        </QueryClientProvider>
      </TestShell>,
    ),
  }
}

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

describe('G02/P6-08 F2：内置主机步骤登记引导、权限门控与建栈 422 提示', () => {
  it('有脚本写权与节点读权时显示登记脚本与查看节点入口，不显示缺权提示', () => {
    renderNotice(['ops.record:read', 'ops.script:write', 'node.agent:read'], 'info', '1.2.0')
    const scriptLink = screen.getByRole('link', { name: O.goScriptsRegister })
    const nodeLink = screen.getByRole('link', { name: O.goNodes })
    expect(scriptLink.getAttribute('href')).toBe('/console/env/lab/ops/scripts')
    expect(nodeLink.getAttribute('href')).toBe('/console/env/lab/assets/nodes')
    expect(screen.getByText(`${O.versionPrefix}1.2.0`)).toBeTruthy()
    expect(screen.queryByText(O.needScriptWrite)).toBeNull()
  })

  it('仅有脚本读权缺写权时显示只读查看入口与缺写权提示', () => {
    renderNotice(['ops.record:read'])
    expect(screen.getByRole('link', { name: O.goScriptsView }).getAttribute('href')).toBe(
      '/console/env/lab/ops/scripts',
    )
    expect(screen.queryByRole('link', { name: O.goNodes })).toBeNull()
    expect(screen.getByText(O.needScriptWrite)).toBeTruthy()
  })

  it('无脚本读权与节点读权时不提供无效链接，仅提示联系有权限成员', () => {
    renderNotice(['deploy.template:read', 'deploy.stack:execute'])
    expect(screen.queryAllByRole('link')).toHaveLength(0)
    expect(screen.getByText(O.needScriptWrite)).toBeTruthy()
  })

  it('建栈遇到 422 时保留安全边界（不回显原始服务端文本、不自动登记脚本），给出版本与登记导航引导', async () => {
    const { container, requests } = mountStackCreate([
      'deploy.template:read',
      'deploy.stack:execute',
      'ops.record:read',
      'ops.script:write',
      'node.agent:read',
    ])

    expect(await screen.findByText(O.stackHint)).toBeTruthy()
    const submitBtn = screen.getByRole('button', { name: msg.apps.stacks.createPage.submit })
    await waitFor(() => expect((submitBtn as HTMLButtonElement).disabled).toBe(false))
    fireEvent.click(submitBtn)

    expect(await screen.findByText(O.notAccepted)).toBeTruthy()
    expect(screen.getByText(O.notAcceptedGuide)).toBeTruthy()
    expect(container.textContent).not.toContain('SECRET_INTERNAL_MSG')
    expect(
      screen.getAllByRole('link', { name: O.goScriptsRegister }).length,
    ).toBeGreaterThanOrEqual(2)
    expect(requests.some((r) => r.path.endsWith('/ops/scripts') && r.method === 'POST')).toBe(false)
  })

  it('sedProfile 与 uncompress 展示步骤描述中的受限 PATH 与 python3 依赖说明，无此依赖的步骤不扩大显示', async () => {
    const sedDesc =
      '在已同步登记脚本的目标节点上执行文本替换（节点受限 PATH=/usr/bin:/bin 需具备 /usr/bin/python3）'
    const uncompressDesc =
      '在已同步登记脚本的目标节点上执行解压（节点受限 PATH=/usr/bin:/bin 需具备 /usr/bin/python3）'
    const copyDesc = '在已同步登记脚本的目标节点上执行复制文件'

    const descriptors = [
      { ...copyFileDescriptor, description: copyDesc, available: true },
      {
        type: 'sedProfile',
        displayName: '文本替换',
        category: 'host',
        targetsHosts: true,
        available: true,
        requires: ['host_channel', 'registered_script'],
        description: sedDesc,
        inputFields: [
          { key: 'hosts', type: 'hosts', required: true },
          { key: 'execUser', type: 'string', required: true },
          {
            key: 'fileParams',
            type: 'array',
            required: true,
            fields: [
              { key: 'filePath', type: 'string', required: true },
              { key: 'oldStr', type: 'string', required: true },
              { key: 'newStr', type: 'string', required: true },
            ],
          },
        ],
      },
      {
        type: 'uncompress',
        displayName: '解压',
        category: 'host',
        targetsHosts: true,
        available: false,
        unavailableReason: '本环境还没有在线的 hiops-agent',
        requires: ['host_channel', 'registered_script'],
        description: uncompressDesc,
        inputFields: [
          { key: 'hosts', type: 'hosts', required: true },
          { key: 'execUser', type: 'string', required: true },
          {
            key: 'fileParams',
            type: 'array',
            required: true,
            fields: [
              { key: 'filePath', type: 'string', required: true },
              { key: 'destPath', type: 'string', required: true },
            ],
          },
        ],
      },
    ]

    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: string) => {
        const url = new URL(input, 'http://localhost')
        if (url.pathname.endsWith('/deploy/step-types')) {
          return Response.json({ items: descriptors })
        }
        return Response.json({ items: [] })
      }),
    )

    const permissions = [
      'deploy.template:write',
      'ops.record:read',
      'ops.script:write',
      'node.agent:read',
    ]
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    client.setQueryData(envKeys.list, [
      {
        id: 'lab',
        appId: 'app-lab',
        name: '实施验证',
        class: 'staging',
        role: 'operator',
        selected: true,
      },
    ])
    client.setQueryData(authKeys.navigation('lab'), {
      environmentId: 'lab',
      items: [],
      permissions,
      envPermissions: permissions,
      platformPermissions: [],
    })

    const steps = [
      {
        key: 's-sed',
        name: '文本替换步骤',
        type: 'sedProfile',
        config: { hosts: [], execUser: '', fileParams: [{ filePath: '', oldStr: '', newStr: '' }] },
      },
      {
        key: 's-unc',
        name: '解压步骤',
        type: 'uncompress',
        config: { hosts: [], execUser: '', fileParams: [{ srcPath: '', destPath: '' }] },
      },
      {
        key: 's-copy',
        name: '复制步骤',
        type: 'copyFile',
        config: { hosts: [], execUser: '', fileParams: [{ srcPath: '', destPath: '' }] },
      },
    ]
    const router = createMemoryRouter(
      [
        {
          path: '/test',
          element: <StepOrchestrator env="lab" steps={steps} onChange={() => undefined} />,
        },
      ],
      { initialEntries: ['/test'] },
    )

    render(
      <TestShell>
        <QueryClientProvider client={client}>
          <ConfirmProvider>
            <RouterProvider router={router} />
          </ConfirmProvider>
        </QueryClientProvider>
      </TestShell>,
    )

    // 默认选中 sedProfile（available=true）：既展示受限 PATH / python3 依赖说明，也保留原有登记引导与权限链接
    expect(await screen.findByText(sedDesc)).toBeTruthy()
    expect(screen.getByText(O.agent)).toBeTruthy()
    expect(screen.getByRole('link', { name: O.goScriptsRegister })).toBeTruthy()

    // 切换到 uncompress（available=false）：仍展示后端返回的受限 PATH / python3 依赖说明
    fireEvent.click(screen.getByText('解压步骤'))
    expect(await screen.findByText(uncompressDesc)).toBeTruthy()
    expect(screen.queryByText(sedDesc)).toBeNull()

    // 切换到 copyFile（无此依赖）：不展示通用 description，保持原有登记引导不变
    fireEvent.click(screen.getByText('复制步骤'))
    await waitFor(() => expect(screen.queryByText(uncompressDesc)).toBeNull())
    expect(screen.queryByText(copyDesc)).toBeNull()
    expect(screen.getByText(O.agent)).toBeTruthy()
  })
})
