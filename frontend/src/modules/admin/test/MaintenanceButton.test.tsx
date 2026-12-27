import { afterEach, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { msg } from '@/i18n'
import { ConfirmProvider } from '@/kit'
import { envKeys } from '@/lib/env'
import { adminKeys, type SystemEnvironment } from '../api'
import { MaintenanceButton } from '../sections/MaintenanceButton'

const M = msg.admin.env.maintenance
const env = {
  id: 'east',
  name: '华东生产',
  class: 'production',
  maintenanceReadOnly: false,
  revision: 7,
} as SystemEnvironment

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

function mount(current: SystemEnvironment, refuse = false) {
  const writes: { method: string; path: string; body: unknown }[] = []
  vi.stubGlobal('fetch', async (path: string, init: RequestInit) => {
    writes.push({ method: init.method!, path, body: JSON.parse(String(init.body)) })
    return refuse
      ? Response.json({ error: { message: '环境已被别人改过，请刷新后重试' } }, { status: 409 })
      : Response.json({ ...current, maintenanceReadOnly: !current.maintenanceReadOnly })
  })
  const client = new QueryClient()
  for (const key of [adminKeys.env(current.id), adminKeys.envs, envKeys.list])
    client.setQueryData(key, [])
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <ConfirmProvider>
          <MaintenanceButton env={current} />
        </ConfirmProvider>
      </QueryClientProvider>
    </TestShell>,
  )
  return { writes, client }
}

async function ask(button: string, title: string) {
  fireEvent.click(screen.getByRole('button', { name: button }))
  const heading = await screen.findByText(title)
  return within(heading.closest('[role="dialog"]') as HTMLElement)
}

it('开始维护先说明影响，确认后按当前修订保存，并刷新列表、详情和环境切换', async () => {
  const { writes, client } = mount(env)
  const dialog = await ask(M.start, M.startTitle(env.name))
  expect(dialog.getByText(M.startBody)).toBeTruthy()
  expect(writes).toEqual([])
  fireEvent.click(dialog.getByRole('button', { name: M.start }))
  await waitFor(() =>
    expect(writes).toEqual([
      {
        method: 'PATCH',
        path: '/api/v1/system/environments/east',
        body: { maintenanceReadOnly: true, revision: 7 },
      },
    ]),
  )
  await screen.findByText(M.started)
  for (const key of [adminKeys.env(env.id), adminKeys.envs, envKeys.list])
    expect(client.getQueryState(key)?.isInvalidated).toBe(true)
})

it('维护中显示结束维护，保存失败时确认框留着并写明原因', async () => {
  const { writes } = mount({ ...env, maintenanceReadOnly: true }, true)
  const dialog = await ask(M.end, M.endTitle(env.name))
  fireEvent.click(dialog.getByRole('button', { name: M.end }))
  await dialog.findByText('环境已被别人改过，请刷新后重试')
  expect(writes[0].body).toEqual({ maintenanceReadOnly: false, revision: 7 })
})
