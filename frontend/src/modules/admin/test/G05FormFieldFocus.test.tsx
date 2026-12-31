import { afterEach, describe, expect, it, vi } from 'vitest'
import { fieldEl } from '@/testing/field'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'

import { TestShell } from '@/testing/shell'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from '@/lib/router'
import { authKeys } from '@/lib/auth'
import { ApiError } from '@/lib/request/errors'
import { adminApi, adminKeys } from '../api'
import { EnvAppsSection } from '../sections/EnvAppsSection'
import { msg } from '@/i18n'
import {
  IntegrationsRuntimeSection,
  IntegrationsSecuritySection,
} from '../sections/IntegrationsSecurityRuntimeSection'
import { ConfirmProvider } from '@/kit'

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
})

function renderWithProviders(ui: React.ReactElement, client: QueryClient) {
  return render(
    <TestShell>
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <ConfirmProvider>{ui}</ConfirmProvider>
        </QueryClientProvider>
      </MemoryRouter>
    </TestShell>,
  )
}

describe('P5-24 G05 非重叠业务表单 422 字段绑定与聚焦', () => {
  it('安全策略表单把后端 outboundAllowlist 422 映射到 allowlistText 并保留草稿', async () => {
    const qc = new QueryClient({
      defaultOptions: {
        queries: { retry: false, staleTime: Infinity },
        mutations: { retry: false },
      },
    })
    const perms = [
      'system.integration:read',
      'system.integration:write',
      'system.user:read',
      'system.user:write',
    ]
    qc.setQueryData(authKeys.me, { user: { id: 'u1', isAdmin: true } })
    qc.setQueryData(authKeys.navigation(''), { permissions: perms, platformPermissions: perms })
    qc.setQueryData(adminKeys.integrationsStatus, { integrations: {}, credentialKeyReady: false })
    qc.setQueryData(adminKeys.settingsAll, {
      security: {
        outboundStrict: true,
        outboundAllowlist: ['https://ok.example'],
        sensitiveWords: [],
        auditRetentionDays: 180,
      },
    })
    qc.setQueryData(adminKeys.authSettings, {
      passwordExpiryDays: 90,
      passwordNoticeDays: 14,
      maxConcurrentSessions: 5,
      idleTimeoutMinutes: 30,
      absoluteTimeoutHours: 24,
    })

    const savePolicy = vi
      .spyOn(adminApi, 'saveAuthPolicy')
      .mockImplementation(async (values) => values)
    const saveSec = vi.spyOn(adminApi, 'saveSecuritySettings').mockRejectedValue(
      new ApiError(422, '校验失败', 'VALIDATION_FAILED', {
        fields: [{ field: 'outboundAllowlist', message: '白名单条目包含非法主机' }],
      }),
    )

    renderWithProviders(<IntegrationsSecuritySection />, qc)
    expect(fieldEl('enforceAdminMfa')).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: msg.admin.integrations.security.authSave }))
    await waitFor(() => expect(savePolicy).toHaveBeenCalledTimes(1))
    expect(savePolicy.mock.calls[0]?.[0]).toEqual(qc.getQueryData(adminKeys.authSettings))
    // 启动时没给加密密钥，要在这里提醒
    expect(screen.getByText(msg.admin.integrations.security.keyMissing)).toBeTruthy()

    const allowlist = fieldEl('allowlistText') as HTMLTextAreaElement
    expect(allowlist).not.toBeNull()
    fireEvent.change(allowlist, { target: { value: 'http://bad-entry.invalid' } })
    const saveBtns = screen.getAllByRole('button', {
      name: msg.admin.integrations.security.outboundSave,
    })
    fireEvent.click(saveBtns[0])

    await waitFor(() => expect(saveSec).toHaveBeenCalledTimes(1))
    await waitFor(() => {
      const explain = document.querySelector('[data-field-error]')
      expect(explain?.textContent).toContain('白名单条目包含非法主机')
    })
    expect(allowlist.value).toBe('http://bad-entry.invalid')
  })

  it('应用抽屉在 422 时将 slug 错误标到输入框下、不关闭抽屉且保留输入', async () => {
    const qc = new QueryClient({
      defaultOptions: {
        queries: { retry: false, staleTime: Infinity },
        mutations: { retry: false },
      },
    })
    const perms = ['env.settings:read', 'env.settings:write']
    qc.setQueryData(authKeys.navigation('main'), {
      environmentId: 'main',
      permissions: perms,
      platformPermissions: [],
      envPermissions: perms,
    })
    qc.setQueryData(adminKeys.applications('main'), { items: [] })

    const cmd = vi.spyOn(adminApi, 'saveApplication').mockRejectedValue(
      new ApiError(422, '字段错误', 'VALIDATION_FAILED', {
        fields: [{ field: 'slug', message: '应用标识仅支持字母、数字和连字符' }],
      }),
    )

    renderWithProviders(<EnvAppsSection envId="main" />, qc)

    fireEvent.click(screen.getAllByRole('button', { name: /新建|添加/ })[0])
    const slugInput = await waitFor(() => {
      const el = fieldEl('slug') as HTMLInputElement | null
      expect(el).not.toBeNull()
      return el!
    })
    const nameInput = fieldEl('name') as HTMLInputElement
    fireEvent.change(slugInput, { target: { value: 'Bad_Slug!' } })
    fireEvent.change(nameInput, { target: { value: '测试应用' } })
    fireEvent.click(screen.getByRole('button', { name: '创建' }))

    await waitFor(() => expect(cmd).toHaveBeenCalledTimes(1))
    await waitFor(() => {
      const explain = document.querySelector('[data-field-error]')
      expect(explain?.textContent).toContain('应用标识仅支持字母、数字和连字符')
    })
    expect(slugInput.value).toBe('Bad_Slug!')
    expect(nameInput.value).toBe('测试应用')
    fireEvent.click(screen.getByRole('button', { name: msg.common.cancel }))
    fireEvent.click(await screen.findByRole('button', { name: msg.common.continueEditing }))
    await waitFor(() => expect(screen.queryByText(msg.common.leaveTitle)).toBeNull())
    expect(fieldEl('slug')).toBe(slugInput)
    expect(slugInput.value).toBe('Bad_Slug!')
    expect(cmd).toHaveBeenCalledTimes(1)
  })
})

it('运行与保留仅保存四类业务记录，审计保留只在安全策略编辑', async () => {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } })
  const perms = ['system.integration:write']
  qc.setQueryData(authKeys.me, { user: { id: 'member' } })
  qc.setQueryData(authKeys.navigation(''), { permissions: perms, platformPermissions: perms })
  const retention = {
    executionLogDays: 14,
    gatewayCallDays: 10,
    checkRunDays: 7,
    webhookDeliveryDays: 5,
  }
  qc.setQueryData(adminKeys.settingsAll, {
    security: { auditRetentionDays: 201 },
    runtime: { externalUrl: '' },
    retention: { ...retention, updatedBy: 'member' },
  })
  const save = vi.spyOn(adminApi, 'saveRetentionPolicy').mockResolvedValue(retention)
  renderWithProviders(<IntegrationsRuntimeSection />, qc)
  expect(screen.queryByText(/审计日志保留天数/)).toBeNull()
  fireEvent.click(await screen.findByRole('button', { name: '保存保留天数' }))
  await waitFor(() => expect(save).toHaveBeenCalledWith(retention))
})
