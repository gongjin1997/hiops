import { cleanup, fireEvent, screen, waitFor, within } from '@testing-library/react'
import { expect, it } from 'vitest'
import { fieldEl } from '@/testing/field'
import { msg } from '@/i18n'
import { authKeys } from '@/lib/auth'
import { mountEnv } from '@/testing/env'
import { Component } from '../routes'

const P = msg.config.certificates

it('现场时区显示并保存已有证书，只读用户没有登记或编辑按钮', async () => {
  const cert = {
    id: 'cert1',
    name: 'test-ca',
    subject: 'CN=example.invalid',
    serviceName: 'order-api',
    expiresAt: '2030-02-01T01:02:03Z',
    daysRemaining: 90,
    expiryStatus: 'ok',
    updatedAt: '2026-09-10T01:02:03.123456Z',
  }

  const mount = (perms: string[]) =>
    mountEnv({
      page: Component,
      at: 'config/certificates',
      perms,
      routes: {
        '/bootstrap': { site: { timezone: 'Asia/Shanghai' } },
        '/config-center/certificates': { items: [cert] },
        'POST /config-center/certificates': cert,
      },
    })
  const page = mount(['config.item:read', 'config.item:write'])
  page.client.setQueryData(authKeys.bootstrap, { site: { timezone: 'Asia/Shanghai' } })
  fireEvent.click(await screen.findByRole('button', { name: msg.common.edit }))
  const dialog = await screen.findByRole('dialog')
  expect(within(dialog).getByText(P.editCert(cert.name))).toBeTruthy()
  expect((fieldEl('expiresAt', dialog) as HTMLInputElement).value).toBe('2030-02-01 09:02:03')
  fireEvent.click(within(dialog).getByRole('button', { name: msg.common.save }))
  await waitFor(() => expect(page.writes()).toHaveLength(1))
  expect(page.writes()[0].body).toMatchObject({
    id: cert.id,
    updatedAt: cert.updatedAt,
    name: cert.name,
    expiresAt: '2030-02-01T01:02:03.000Z',
  })
  cleanup()

  const viewer = mount(['config.item:read'])
  await screen.findByText(cert.name)
  expect(screen.queryByRole('button', { name: P.addCert })).toBeNull()
  expect(screen.queryByRole('button', { name: msg.common.edit })).toBeNull()

  expect(viewer.calls.map((c) => c.method + ' ' + c.path).sort()).toEqual([
    'GET /bootstrap',
    'GET /config-center/certificates',
  ])
})

it('按名称、服务和主题搜索，状态筛选把服务端的两套写法算作同一种', async () => {
  const cert = (name: string, expiryStatus: string, serviceName = '') => ({
    id: name,
    name,
    serviceName,
    expiryStatus,
    expiresAt: '2030-02-01T01:02:03Z',
    daysRemaining: 1,
  })
  mountEnv({
    page: Component,
    at: 'config/certificates?status=expiring_soon',
    perms: ['config.item:read'],
    routes: {
      '/config-center/certificates': {
        items: [
          cert('site', 'ok', 'web'),
          cert('gateway', 'expiring', 'api'),
          cert('report', 'expiring_soon', 'web'),
        ],
      },
    },
  })
  expect(await screen.findByText('gateway')).toBeTruthy()
  expect(screen.getByText('report')).toBeTruthy()
  expect(screen.queryByText('site')).toBeNull()
  fireEvent.change(screen.getByRole('searchbox'), { target: { value: 'WEB' } })
  fireEvent.click(screen.getByRole('button', { name: msg.common.query }))
  await waitFor(() => expect(screen.queryByText('gateway')).toBeNull())
  expect(screen.getByText('report')).toBeTruthy()
})
