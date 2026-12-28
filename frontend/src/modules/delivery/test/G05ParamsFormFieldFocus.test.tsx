import { afterEach, describe, expect, it, vi } from 'vitest'
import { fieldEl } from '@/testing/field'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'

import { TestShell } from '@/testing/shell'
import { msg } from '@/i18n'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { api } from '@/lib/request/client'
import { ApiError } from '@/lib/request/errors'
import { groupListKey } from '@/lib/query/hosts'
import { deliveryKeys } from '../api'
import { ParamsPage } from '../pages/ParamsPage'
import { ConfirmProvider } from '@/kit'

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
})

describe('P5-24 G05 工程参数部署规划与参数抽屉 422 字段定位', () => {
  it('部署规划抽屉遇到 bindings[0].workPath 422 时把错误标到对应字段并保留输入', async () => {
    const qc = new QueryClient({
      defaultOptions: {
        queries: { retry: false, staleTime: Infinity },
        mutations: { retry: false },
      },
    })
    const env = 'main'
    const perms = ['delivery.param:read', 'delivery.param:write', 'cmdb.asset:read']
    qc.setQueryData(authKeys.me, { user: { id: 'u1', isAdmin: true } })
    qc.setQueryData(authKeys.navigation(env), {
      environmentId: env,
      permissions: perms,
      platformPermissions: [],
      envPermissions: perms,
    })
    qc.setQueryData(envKeys.list, [{ id: env, name: '主环境' }])
    qc.setQueryData(deliveryKeys.envVersions(env), {
      items: [{ id: 'pv-1', product: 'demo-prod', version: '1.0.0' }],
      total: 1,
    })
    qc.setQueryData(deliveryKeys.version('pv-1'), {
      id: 'pv-1',
      product: 'demo-prod',
      version: '1.0.0',
      services: [{ name: 'svc-api', defaultReplicas: 1 }],
      parameters: [],
    })
    qc.setQueryData(deliveryKeys.sitePlan(env, 'demo-prod', 'pv-1'), {
      bindings: [
        {
          serviceName: 'svc-api',
          hosts: [],
          replicas: 1,
          workPath: '/opt/app',
        },
      ],
      parameters: [],
    })
    qc.setQueryData(groupListKey(env), [])

    vi.spyOn(api, 'get').mockResolvedValue({ items: [] })
    const put = vi.spyOn(api, 'put').mockRejectedValue(
      new ApiError(422, '工作路径不合法', 'VALIDATION_FAILED', {
        fields: [{ field: 'bindings[0].workPath', message: '工作目录必须为绝对路径' }],
      }),
    )

    const router = createMemoryRouter(
      [{ path: '/console/env/:env/delivery/params/:tab', element: <ParamsPage /> }],
      { initialEntries: ['/console/env/main/delivery/params/plan'] },
    )
    render(
      <TestShell>
        <QueryClientProvider client={qc}>
          <ConfirmProvider>
            <RouterProvider router={router} />
          </ConfirmProvider>
        </QueryClientProvider>
      </TestShell>,
    )

    fireEvent.click(await screen.findByRole('button', { name: /编辑规划|编辑/ }))
    const workPath = await waitFor(() => {
      const el = fieldEl('workPath') as HTMLInputElement | null
      expect(el).not.toBeNull()
      return el!
    })
    fireEvent.change(workPath, { target: { value: 'relative/bad/path' } })
    fireEvent.click(screen.getByRole('button', { name: '保存' }))

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1))
    await waitFor(() => {
      const explain = document.querySelector('[data-field-error]')
      expect(explain?.textContent).toContain('工作目录必须为绝对路径')
    })
    expect(workPath.value).toBe('relative/bad/path')
    fireEvent.click(screen.getByRole('button', { name: msg.common.cancel }))
    fireEvent.click(await screen.findByRole('button', { name: msg.common.continueEditing }))
    await waitFor(() => expect(screen.queryByText(msg.common.leaveTitle)).toBeNull())
    expect(fieldEl('workPath')).toBe(workPath)
    expect(workPath.value).toBe('relative/bad/path')
    expect(put).toHaveBeenCalledTimes(1)
  })
})
