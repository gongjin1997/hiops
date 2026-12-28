// W09 回归测试：服务检查的脚本名称与执行用户统一使用 RemoteSelect 候选接口，禁止全量 /ops/scripts 与详情回退，禁止无权手填绕开授权。
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { fieldEl } from '@/testing/field'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import type { CheckDefinition, ScriptCandidateListResponse } from '@/api/schema'
import { msg } from '@/i18n'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { ChecksPage } from '../pages/ChecksPage'
import { CheckScriptField } from '../checks/ScriptCheckInputs'
import L from '../checks/messages.json'

const C = msg.monitor.checks
const M = msg.monitor.common
const BASE_PERMS = ['observe.metric:read', 'observe.check:write']

type Submission = { method: string; path: string; body: Record<string, unknown> }

function assertNoFullScriptsRead(reads: string[]) {
  const illegal = reads.filter((r) => {
    const pathname = r.split('?')[0] ?? r
    return /\/ops\/scripts(\/|$)/.test(pathname) && !pathname.endsWith('/ops/scripts/candidates')
  })
  expect(illegal).toEqual([])
}

function mount(
  options: {
    grants?: string[]
    rows?: CheckDefinition[]
    scriptNames?: Record<string, string>
    scriptHandler?: (url: URL) => Response | ScriptCandidateListResponse
    accountsStatus?: number
  } = {},
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(envKeys.list, [
    { id: 'lab', name: '验证环境', class: 'development' },
    { id: 'prod', name: '生产环境', class: 'production' },
  ])
  client.setQueryData(authKeys.navigation('lab'), {
    environmentId: 'lab',
    permissions: options.grants ?? [...BASE_PERMS, 'ops.record:read'],
  })
  client.setQueryData(authKeys.navigation('prod'), {
    environmentId: 'prod',
    permissions: options.grants ?? [...BASE_PERMS, 'ops.record:read'],
  })

  const submissions: Submission[] = []
  const reads: string[] = []

  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: string, init?: RequestInit) => {
      const method = init?.method ?? 'GET'
      const url = new URL(input, 'http://localhost')
      const path = url.pathname + url.search
      if (method === 'GET') {
        reads.push(path)
        if (url.pathname.endsWith('/notification-options')) return Response.json({ items: [] })
        if (url.pathname.endsWith('/checks'))
          return Response.json({ items: options.rows ?? [], scriptNames: options.scriptNames })
        if (url.pathname.endsWith('/ops/scripts/candidates')) {
          if (options.scriptHandler) {
            const out = options.scriptHandler(url)
            return out instanceof Response ? out : Response.json(out)
          }
          const q = url.searchParams.get('q') ?? ''
          const cursor = url.searchParams.get('cursor') ?? ''
          if (q === 'probe') {
            return Response.json({
              items: [
                {
                  id: 'script-page2',
                  name: 'probe_page2.sh',
                  description: '检索命中脚本',
                  disabled: false,
                },
              ],
              nextCursor: '',
            })
          }
          if (q === 'missing') {
            return Response.json({ items: [], nextCursor: '' })
          }
          if (!cursor) {
            return Response.json({
              items: [
                {
                  id: 'health_probe.sh',
                  name: 'health_probe.sh',
                  description: '健康探测',
                  disabled: false,
                },
                {
                  id: 'tampered_script.sh',
                  name: 'tampered_script.sh',
                  description: '已变更脚本',
                  disabled: true,
                  disabledReason: '脚本摘要不一致，请重新登记',
                },
              ],
              nextCursor: 'scr-page-2',
            })
          }
          return Response.json({
            items: [
              {
                id: 'script-page2',
                name: 'probe_page2.sh',
                description: '第二页脚本',
                disabled: false,
              },
            ],
            nextCursor: '',
          })
        }
        if (url.pathname.endsWith('/ops/accounts/candidates')) {
          if (options.accountsStatus && options.accountsStatus !== 200) {
            return Response.json(
              { error: { code: 'FORBIDDEN', message: 'denied' } },
              { status: options.accountsStatus },
            )
          }
          const cursor = url.searchParams.get('cursor') ?? ''
          if (!cursor) {
            return Response.json({
              items: [{ id: 'ops_runner', name: '运维账号' }],
              nextCursor: 'acc-page-2',
            })
          }
          return Response.json({ items: [{ id: 'app_checker', name: '巡检账号' }], nextCursor: '' })
        }
      }
      if (
        (method === 'POST' || method === 'PUT' || method === 'PATCH') &&
        /\/checks(\/[^/]+)?$/.test(url.pathname)
      ) {
        const body = JSON.parse(String(init?.body ?? '{}')) as Record<string, unknown>
        const matchedId = url.pathname.match(/\/checks\/([^/]+)$/)?.[1]
        submissions.push({ method, path, body })
        return Response.json(
          { ...body, id: matchedId ? decodeURIComponent(matchedId) : 'chk-new', projectId: 'lab' },
          { status: method === 'POST' ? 201 : 200 },
        )
      }
      return Response.json({ items: [] })
    }),
  )

  const router = createMemoryRouter([{ path: '/:env', element: <ChecksPage /> }], {
    initialEntries: ['/lab'],
  })
  render(
    <TestShell>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </TestShell>,
  )
  return { client, router, submissions, reads }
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

async function openScriptForm() {
  fireEvent.click(await screen.findByRole('button', { name: C.create }))
  await screen.findByRole('dialog')
  const typeInput = fieldEl('checkType') as HTMLInputElement
  fireEvent.mouseDown(typeInput)
  const opt = (await screen.findAllByText(C.types.script)).find(
    (el) => el.closest('[role="option"]') || !el.closest('[role="dialog"]'),
  )
  fireEvent.click(opt!)
  await waitFor(() => expect(fieldEl('scriptId')).toBeTruthy())
}

describe('W09 服务检查脚本与执行账号候选选择（RemoteSelect 确定契约）', () => {
  it('仅调用 /ops/scripts/candidates 分页与检索，展示禁用原因且不可选，提交只存 config.scriptId 且零全量请求', async () => {
    const { submissions, reads } = mount()
    await openScriptForm()

    expect(reads.some((r) => r.includes('/ops/scripts'))).toBe(false)
    expect(reads.some((r) => r.includes('/ops/accounts/candidates'))).toBe(false)

    fireEvent.change(fieldEl('name')!, { target: { value: '脚本探活检查' } })

    // 1. 打开脚本下拉：首屏展示启用项和禁用原因，禁用项不可选
    const scriptInput = fieldEl('scriptId') as HTMLInputElement
    fireEvent.mouseDown(scriptInput)
    expect(await screen.findByRole('option', { name: /^health_probe\.sh/ })).toBeTruthy()
    expect(screen.getByText('脚本摘要不一致，请重新登记')).toBeTruthy()
    const disabledVisible = document.querySelector(
      '[role="option"][title="tampered_script.sh"]',
    ) as HTMLElement
    expect(disabledVisible).toBeTruthy()
    expect(disabledVisible.getAttribute('aria-disabled')).toBe('true')
    expect(disabledVisible.getAttribute('aria-disabled')).toBe('true')
    fireEvent.click(disabledVisible)
    expect(screen.queryByRole('dialog')).toBeTruthy()
    const candidateUrls = () =>
      reads
        .map((r) => new URL(r, 'http://localhost'))
        .filter((u) => u.pathname.endsWith('/ops/scripts/candidates'))
    expect(
      candidateUrls().some(
        (u) =>
          u.searchParams.get('limit') === '20' &&
          !(u.searchParams.get('q') ?? '') &&
          !(u.searchParams.get('cursor') ?? ''),
      ),
    ).toBe(true)

    // 2. 游标翻页：末页 nextCursor="" 停止翻页
    fireEvent.click(await screen.findByRole('button', { name: msg.common.select.more }))
    expect(await screen.findByText('第二页脚本')).toBeTruthy()
    expect(document.querySelector('[role="option"][title="probe_page2.sh"]')).toBeTruthy()
    expect(
      candidateUrls().some(
        (u) =>
          u.searchParams.get('limit') === '20' && u.searchParams.get('cursor') === 'scr-page-2',
      ),
    ).toBe(true)
    expect(screen.queryByRole('button', { name: msg.common.select.more })).toBeNull()

    // 3. 远程检索无匹配提示后，再检索并选中第二页脚本（highlight 会将命中词包在 <strong> 内，通过描述定位检索结果）
    fireEvent.change(scriptInput, { target: { value: 'missing' } })
    expect(await screen.findByText(L.scriptNoMatch)).toBeTruthy()
    fireEvent.change(scriptInput, { target: { value: 'probe' } })
    await waitFor(() =>
      expect(
        candidateUrls().some(
          (u) => u.searchParams.get('q') === 'probe' && u.searchParams.get('limit') === '20',
        ),
      ).toBe(true),
    )
    fireEvent.click(await screen.findByText('检索命中脚本'))

    // 4. 执行账号远程下拉：支持游标翻页并选中第二页账号
    fireEvent.mouseDown(fieldEl('executeUser')!)
    expect(await screen.findByRole('option', { name: '运维账号 (ops_runner)' })).toBeTruthy()
    fireEvent.click(await screen.findByRole('button', { name: msg.common.select.more }))
    await waitFor(() =>
      expect(
        document.querySelector('[role="option"][title="巡检账号 (app_checker)"]'),
      ).toBeTruthy(),
    )
    fireEvent.click(
      document.querySelector('[role="option"][title="巡检账号 (app_checker)"]') as HTMLElement,
    )

    const dialog = within(screen.getByRole('dialog'))
    fireEvent.click(dialog.getByRole('button', { name: M.create }))

    await screen.findByText(C.created)
    expect(submissions).toHaveLength(1)
    expect(submissions[0]!.body).toMatchObject({
      name: '脚本探活检查',
      checkType: 'script',
      executor: 'node',
      config: {
        scriptId: 'script-page2',
        executeUser: 'app_checker',
      },
    })
    expect(submissions[0]!.body.config).not.toHaveProperty('scriptName')
    expect(submissions[0]!.body.config).not.toHaveProperty('scriptDigest')
    assertNoFullScriptsRead(reads)
  })

  it('编辑检查用当前名称回显，候选为空时仍保留已绑定的登记编号', async () => {
    const existing: CheckDefinition = {
      id: '42',
      projectId: 'lab',
      name: '既有脚本检查',
      checkType: 'script',
      executor: 'node',
      status: 'active',
      scopeType: 'periodic',
      config: { scriptId: 'script-existing', executeUser: 'ops_runner' },
      attempts: 1,
      intervalSeconds: 5,
      timeoutSeconds: 10,
      passThresholdPercent: 100,
      periodSeconds: 60,
      alertAfterFailures: 3,
      startupDelaySeconds: 0,
    }
    const { submissions, reads } = mount({
      scriptNames: { 'script-existing': 'health_probe.sh' },
      rows: [existing],
      scriptHandler: () => ({ items: [], nextCursor: '' }),
    })

    await screen.findByText('既有脚本检查')
    fireEvent.click(await screen.findByRole('button', { name: '更多' }))
    fireEvent.click(await screen.findByText(M.edit))
    const dialog = within(await screen.findByRole('dialog'))
    expect(dialog.getByText('health_probe.sh')).toBeTruthy()
    expect(document.body.textContent).not.toContain('script-existing')

    // 展开空态验证
    fireEvent.mouseDown(fieldEl('scriptId')!)
    expect(await screen.findByText(L.scriptEmpty)).toBeTruthy()

    fireEvent.change(fieldEl('name')!, { target: { value: '既有脚本检查-改名' } })
    fireEvent.click(dialog.getByRole('button', { name: M.save }))
    await screen.findByText(C.saved)
    expect(submissions).toHaveLength(1)
    expect(submissions[0]!.body.config).toEqual({
      scriptId: 'script-existing',
      executeUser: 'ops_runner',
    })
    assertNoFullScriptsRead(reads)
  })

  it('无 ops.record:read 时展示受阻提示且不退化为自由手填，零候选及全量请求', async () => {
    const { reads } = mount({ grants: BASE_PERMS })
    await openScriptForm()

    const scriptInput = fieldEl('scriptId') as HTMLInputElement
    const accountInput = fieldEl('executeUser') as HTMLInputElement
    expect(scriptInput.getAttribute('role')).toBe('combobox')
    expect(accountInput.getAttribute('role')).toBe('combobox')

    fireEvent.mouseDown(scriptInput)
    expect(await screen.findByText(L.scriptDenied)).toBeTruthy()
    fireEvent.change(scriptInput, { target: { value: 'manual_bypass.sh' } })
    fireEvent.keyDown(scriptInput, { key: 'Enter' })
    expect(screen.queryByRole('option', { name: 'manual_bypass.sh' })).toBeNull()

    fireEvent.mouseDown(accountInput)
    expect(await screen.findByText(msg.ops.accountChoice.denied)).toBeTruthy()

    expect(reads.some((r) => r.includes('/ops/scripts') || r.includes('/ops/accounts'))).toBe(false)
    assertNoFullScriptsRead(reads)
  })

  it('重开遇到 403、切换环境或撤权立即清空陈旧候选且绝不回退 /ops/scripts', async () => {
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Infinity } },
    })
    const reads: string[] = []
    let revoked = false
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: string) => {
        const url = new URL(input, 'http://localhost')
        reads.push(url.pathname + url.search)
        if (revoked)
          return Response.json({ error: { code: 'FORBIDDEN', message: 'denied' } }, { status: 403 })
        if (url.pathname.includes('/environments/env-b/')) {
          return Response.json({
            items: [{ id: 'env_b_only.sh', name: 'env_b_only.sh', disabled: false }],
            nextCursor: '',
          })
        }
        return Response.json({
          items: [{ id: 'env_a_only.sh', name: 'env_a_only.sh', disabled: false }],
          nextCursor: '',
        })
      }),
    )

    const onChange = vi.fn()
    const wrap = (env: string, canReadOps: boolean) => (
      <QueryClientProvider client={client}>
        <CheckScriptField
          id="scriptId"
          env={env}
          canReadOps={canReadOps}
          value=""
          onChange={onChange}
        />
      </QueryClientProvider>
    )

    const view = render(wrap('env-a', true))
    fireEvent.mouseDown(document.getElementById('scriptId')!)
    expect(await screen.findByRole('option', { name: 'env_a_only.sh' })).toBeTruthy()

    // 切换环境：旧环境候选立即清空，只读新环境候选
    view.rerender(wrap('env-b', true))
    expect(screen.queryByRole('option', { name: 'env_a_only.sh' })).toBeNull()
    fireEvent.mouseDown(document.getElementById('scriptId')!)
    expect(await screen.findByRole('option', { name: 'env_b_only.sh' })).toBeTruthy()
    expect(screen.queryByRole('option', { name: 'env_a_only.sh' })).toBeNull()

    // 撤权（canReadOps 变 false）：旧候选立即清空，重开仅见无权限提示且不发请求
    const countBeforeRevoke = reads.length
    view.rerender(wrap('env-b', false))
    expect(screen.queryByRole('option', { name: 'env_b_only.sh' })).toBeNull()
    fireEvent.mouseDown(document.getElementById('scriptId')!)
    expect(await screen.findByText(L.scriptDenied)).toBeTruthy()
    expect(reads).toHaveLength(countBeforeRevoke)

    // 服务端返回 403 失权：清空候选并给出无权限提示
    revoked = true
    await act(async () => {
      view.rerender(wrap('env-b', true))
    })
    fireEvent.mouseDown(document.getElementById('scriptId')!)
    expect(await screen.findByText(L.scriptDenied)).toBeTruthy()
    expect(screen.queryByRole('option', { name: 'env_b_only.sh' })).toBeNull()

    assertNoFullScriptsRead(reads)
  })
})
