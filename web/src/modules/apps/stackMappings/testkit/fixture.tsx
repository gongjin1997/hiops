import { act, cleanup, fireEvent, render, screen, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { afterEach, beforeEach, vi } from 'vitest'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { msg } from '@/i18n'
import { Component } from '../../routes'
import type { StackOpsConfig } from '../../api'

export const E = msg.apps.editor.ops
export const rights = ['deploy.template:read', 'deploy.template:write', 'ops.record:read']
export const script = {
  id: 's',
  appId: 'app',
  scriptName: 'sample',
  sha256: 'a'.repeat(64),
  status: 'approved',
  paramRules: { region: '[a-z]+', extra: '.*' },
}
export const next = {
  ...script,
  id: 'next',
  scriptName: 'secondary',
  sha256: 'b'.repeat(64),
  paramRules: { target: '.*' },
}
export const command = {
  id: 'cmd',
  commandName: 'first',
  scriptId: 's',
  scriptName: script.scriptName,
  execUser: 'bound',
  timeoutSeconds: 45,
  paramMappings: { region: 'blue' },
}
export const check = {
  id: 'check',
  name: 'existing',
  checkType: 'http',
  config: { url: 'https://example.invalid' },
  timeoutSeconds: 11,
}
export const ops: StackOpsConfig = {
  templateId: 't',
  templateVersion: 'v2',
  commands: [command],
  statusChecks: [check],
}
const env = '/api/v1/environments/main'
const tpl = env + '/deploy/templates/t'
export const path = tpl + '/stack-ops?version=v2'
type Setup = {
  data?: StackOpsConfig
  permissions?: string[]
  items?: object[]
  version?: string
  common?: boolean
  product?: boolean
  frozen?: boolean
  put?: (value: StackOpsConfig) => Promise<Response>
}
export const click = async (name: string) =>
  fireEvent.click(await screen.findByRole('button', { name }))
export const panel = () => within(screen.getByRole('dialog'))
export const change = (name: string, value: string) =>
  fireEvent.change(screen.getByLabelText(name), { target: { value } })
export const choose = async (name: string, value: string) => {
  fireEvent.mouseDown(await screen.findByRole('combobox', { name }))
  fireEvent.click(await screen.findByText(value, { selector: "[role='option'] *" }))
}
export const save = () => click(E.saveOps)
export async function mount(options: Setup = {}) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  const grant = (permissions: string[]) =>
    client.setQueryData(authKeys.navigation('main'), { environmentId: 'main', permissions })
  grant(options.permissions ?? rights)
  client.setQueryData(envKeys.list, [{ id: 'main', appId: 'app' }])
  client.setQueryData(authKeys.me, { user: { id: 'u' } })
  const steps = options.common ? [{ key: 'one', type: 'common', name: 'common', config: {} }] : []
  const record = {
    id: 't',
    name: 'Demo',
    version: 'v2',
    revision: 'rev2',
    parameters: [],
    steps,
    readOnly: !!options.product,
  }
  const old = { ...record, version: 'v1', revision: 'rev1' }
  const calls: string[] = [],
    writes: StackOpsConfig[] = []
  let data = options.data ?? ops
  vi.stubGlobal('fetch', async (url: string, init: RequestInit) => {
    calls.push(init.method + ' ' + url)
    if (init.method === 'PUT' && url === path) {
      const value = JSON.parse(String(init.body))
      writes.push(value)
      if (options.put) return options.put(value)
      data = { ...data, ...value }
      return Response.json(data)
    }
    if (init.method !== 'GET') throw Error('unexpected write')
    if (url === tpl + '/versions')
      return Response.json({
        templateId: 't',
        currentVersion: 'v2',
        revision: 'rev2',
        items: [old, { ...record, current: true }],
      })
    if (url === tpl || url.startsWith(tpl + '/versions/v2')) return Response.json(record)
    if (url === tpl + '/versions/v1') return Response.json(old)
    if (url === env + '/ops/scripts')
      return Response.json({ items: options.items ?? [script, next] })
    if (url === path) return Response.json(data)
    if (url === tpl + '/stack-ops?version=v1')
      return Response.json({ ...data, templateVersion: 'v1' })
    return Response.json({ items: [] })
  })
  const suffix = options.frozen
    ? 'versions/v2/revisions/rev2'
    : options.version
      ? 'versions/' + options.version
      : 'edit'
  const router = createMemoryRouter(
    [{ path: '/console/env/:env/apps/*', element: <Component /> }],
    { initialEntries: ['/console/env/main/apps/templates/t/' + suffix] },
  )
  render(
    <QueryClientProvider client={client}>
      <TestShell>
        <RouterProvider router={router} />
      </TestShell>
    </QueryClientProvider>,
  )
  await screen.findByDisplayValue('Demo')
  fireEvent.click(await screen.findByRole('tab', { name: /堆栈运维/ }))
  return {
    calls,
    writes,
    router,
    grant: async (perms: string[]) =>
      act(async () => {
        grant(perms)
      }),
  }
}
beforeEach(() => {
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})
