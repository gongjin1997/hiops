// DEF-FE-06 回归测试：审计日志与操作日志中文化动作/对象、短 ID、动作列不误归操作列且默认隐藏来源地址。
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryRouter, RouterProvider } from '@/lib/router'

import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { AuditPage } from '@/modules/audit/pages/AuditPage'
import { OperationLogPage } from '@/modules/admin/pages/OperationLogPage'
import {
  formatAuditAction,
  formatAuditActor,
  formatAuditObject,
  formatAuditResourceType,
} from '../format'

const LONG_ID = '4796dbbe289b0ddc80c977745c220a11'
const PERMS = ['audit.log:read', 'audit.log:export', 'admin.oplog:read']

function mountAudit() {
  vi.stubGlobal(
    'fetch',
    vi.fn(async () =>
      Response.json({
        items: [
          {
            id: 1,
            projectId: 'lab',
            occurredAt: '2026-12-17T12:00:00Z',
            actorId: 'initial-admin',
            actorName: 'initial-admin',
            actorType: 'user',
            action: 'ops.command.execute',
            resourceType: 'ops_job',
            resourceId: LONG_ID,
            outcome: 'success',
            sourceIp: '192.168.2.20',
            requestId: LONG_ID,
            verificationStatus: 'verified',
            detail: { command: 'uptime' },
          },
        ],
        total: 1,
        hasMore: false,
      }),
    ),
  )
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(authKeys.bootstrap, { site: { timezone: 'Asia/Shanghai' } })
  client.setQueryData(authKeys.me, {
    user: { id: 'u1', name: '管理员', username: 'admin', isAdmin: true, subjectType: 'user' },
    platformPermissions: PERMS,
    envPermissions: PERMS,
  })
  client.setQueryData(envKeys.list, [
    {
      id: 'lab',
      name: '实施验证',
      class: 'staging',
      level: 'manage',
      selected: true,
    },
  ])
  client.setQueryData(authKeys.navigation('lab'), {
    environmentId: 'lab',
    items: [],
    permissions: PERMS,
    envPermissions: PERMS,
    platformPermissions: PERMS,
  })
  const router = createMemoryRouter([{ path: '/console/env/:env/audit', element: <AuditPage /> }], {
    initialEntries: ['/console/env/lab/audit'],
  })
  return render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  )
}

function mountOpLog(initialEntry = '/console/admin/operation-log') {
  const calls: URLSearchParams[] = []
  vi.stubGlobal(
    'fetch',
    vi.fn(async (url: string) => {
      const route = new URL(url, 'https://fixture.invalid')
      expect(route.pathname).toBe('/api/v1/system/audit-logs')
      const params = route.searchParams
      calls.push(params)
      if (params.get('before') === 'invalid')
        return Response.json({ error: { message: 'invalid cursor' } }, { status: 400 })
      const second = params.get('before') === 'next-page'
      return Response.json({
        items: [
          {
            id: second ? 8 : 2,
            occurredAt: '2026-12-17T12:00:00Z',
            actorId: 'initial-admin',
            actorName: second ? '值班同事' : '平台管理员',
            actorType: 'user',
            action: 'auth.login',
            resourceType: 'auth',
            resourceId: 'initial-admin',
            outcome: 'success',
            sourceIp: '127.0.0.1',
            requestId: LONG_ID,
            verificationStatus: 'verified',
            detail: {},
          },
        ],
        hasMore: !second,
        first: 'first-page',
        next: second ? undefined : 'next-page',
        total: second ? 0 : 2,
      })
    }),
  )
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(authKeys.bootstrap, { site: { timezone: 'Asia/Shanghai' } })
  const router = createMemoryRouter(
    [{ path: '/console/admin/operation-log', element: <OperationLogPage /> }],
    { initialEntries: [initialEntry] },
  )
  return {
    calls,
    ...render(
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    ),
  }
}

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

describe('DEF-FE-06：审计与操作日志格式化与表格列宽收口', () => {
  it('将内部动作码、资源类型、initial-admin 与 32 位 ID 转为可读中文并保留完整原始标题', () => {
    expect(formatAuditAction('auth.login')).toBe('登录平台')
    expect(formatAuditAction('ops.command.execute')).toBe('执行运维命令')
    expect(formatAuditAction('cmdb.topology_node.update')).toBe('编辑业务节点')
    expect(formatAuditAction('cmdb.master_data.create')).toBe('新建基础数据')
    expect(formatAuditAction('cmdb.process.update')).toBe('编辑进程')
    expect(formatAuditAction('cmdb.dynamic_group.create')).toBe('新建动态分组')
    expect(formatAuditAction('delivery.project.start')).toBe('交付 / 交付工程 · 启动')
    expect(formatAuditActor('initial-admin', 'initial-admin')).toBe('初始管理员')
    const obj = formatAuditObject('ops_job', LONG_ID)
    expect(obj.text).toBe('运维作业 · 4796dbbe…')
    expect(obj.title).toBe(`ops_job / ${LONG_ID}`)
    expect(formatAuditObject('auth', 'initial-admin').text).toBe('账号会话 · 初始管理员')
    // W08：账号、凭据、会话与环境成员动作及对象译文，以及 32 位主体编号缩略
    expect(formatAuditAction('account.create')).toBe('新建用户')
    expect(formatAuditAction('credential.change')).toBe('修改密码')
    expect(formatAuditAction('credential.reset')).toBe('重置密码')
    expect(formatAuditAction('session.revoke_all')).toBe('注销全部会话')
    expect(formatAuditAction('environment.member.set')).toBe('设置环境成员')
    expect(formatAuditAction('environment.member.remove')).toBe('移除环境成员')
    expect(formatAuditResourceType('credential')).toBe('登录凭据')
    expect(formatAuditResourceType('session')).toBe('登录会话')
    expect(formatAuditObject('credential', LONG_ID)).toEqual({
      text: '登录凭据 · 4796dbbe…',
      title: `credential / ${LONG_ID}`,
    })
    expect(formatAuditObject('environment', 'inspection / read')).toEqual({
      text: '环境 · inspection / 只读',
      title: 'environment / inspection / read',
    })
    expect(formatAuditObject('environment', 'ops-user / operate')).toEqual({
      text: '环境 · ops-user / 实施',
      title: 'environment / ops-user / operate',
    })
    expect(formatAuditActor('', LONG_ID)).toBe('4796dbbe…')
    expect(formatAuditActor(undefined, '01234567-89ab-cdef-0123-456789abcdef')).toBe('01234567…')
  })

  it('审计日志动作列排在对象列之前（不再被误钉右侧）、默认隐藏来源地址且不裸显 32 位 ID', async () => {
    const { container } = mountAudit()
    expect(await screen.findByText('执行运维命令')).toBeTruthy()
    const headers = Array.from(container.querySelectorAll('thead th')).map((th) =>
      th.textContent?.trim(),
    )
    expect(headers).toEqual(['时间', '操作人', '动作', '对象', '结果'])
    expect(headers).not.toContain('来源地址')
    expect(container.textContent).not.toContain(LONG_ID)
    expect(container.textContent).toContain('初始管理员')

    fireEvent.click(screen.getByRole('button', { name: '执行运维命令' }))
    expect(await screen.findByText('签名有效')).toBeTruthy()
    expect(screen.getByText('ops.command.execute')).toBeTruthy()
  })

  it('操作日志默认隐藏来源地址、动作列顺序正常且中文显示登录与对象', async () => {
    const { container } = mountOpLog()
    expect(await screen.findByText('登录平台')).toBeTruthy()
    const headers = Array.from(container.querySelectorAll('thead th')).map((th) =>
      th.textContent?.trim(),
    )
    expect(headers).toEqual(['时间', '操作人', '动作', '对象', '结果'])
    expect(headers).not.toContain('来源地址')
    expect(container.textContent).toContain('账号会话 · 初始管理员')
  })
  it('操作日志的续页链接失效时可清除游标并回到首页', async () => {
    const { calls } = mountOpLog('/console/admin/operation-log?before=invalid&range=all')
    fireEvent.click(await screen.findByRole('button', { name: '回到首页' }))
    await screen.findByText('平台管理员')
    expect(calls.map((q) => q.get('before'))).toEqual(['invalid', null])
  })
  it.each(['', '?range=custom&from=2025-01-01&to=2025-01-03', '?range=all'])(
    '操作日志 %s 按原时间范围翻页，回到首屏复用记录上界，刷新后释放',
    async (suffix) => {
      const { calls } = mountOpLog('/console/admin/operation-log' + suffix)
      await screen.findByText('登录平台')
      fireEvent.click(screen.getByText('下一页'))
      await screen.findByText('值班同事')
      fireEvent.click(screen.getByText('上一页'))
      await screen.findByText('平台管理员')
      expect(calls.map((q) => q.get('before'))).toEqual([null, 'next-page', 'first-page'])
      for (const name of ['from', 'to']) {
        expect(calls[0].has(name)).toBe(suffix !== '?range=all')
        expect(new Set(calls.map((q) => q.get(name))).size).toBe(1)
      }
      fireEvent.click(screen.getByRole('button', { name: /刷新/ }))
      await waitFor(() => expect(calls).toHaveLength(4))
      expect(calls[3].has('before')).toBe(false)
    },
  )
})

describe('后端按类别拼出来的动作', () => {
  // 这些动作在后端是“前缀 + 变量”，搜不到整串，漏了就会把英文键名直接显示给人看
  const composed: [string, string[]][] = [
    ['incident', ['ack', 'close']],
    ['schedule.manual', ['started', 'skipped', 'blocked']],
    ['schedule.scheduled', ['started', 'skipped', 'blocked']],
    ['delivery.item', ['skip', 'waive', 'reconcile', 'confirm_succeeded', 'confirm_removed']],
    ['delivery.param.global', ['create', 'update', 'delete', 'import']],
    ['deploy.stack', ['cancel', 'retry', 'reconcile', 'confirm-succeeded', 'abandon']],
    ['deploy.rungroup', ['create', 'update', 'delete', 'version', 'execute']],
    ['deploy.component', ['create', 'update']],
    ['environment.database_connection', ['create', 'update', 'delete']],
    ['environment.database_connection.test', ['success', 'failed']],
    ['gateway.rule.batch', ['grant']],
    ['gateway.upstream', ['create', 'update', 'delete']],
    ['k8s.manifest', ['save', 'adopt', 'ignore']],
    ['ops.file_collect.directory', ['grant', 'revoke']],
    ['release', ['deploy', 'retry', 'rollback', 'cancel']],
    ['sso.login', ['oidc', 'ldap']],
    ['sso.auto_provision', ['oidc', 'ldap']],
    ['system.integration.store', ['create', 'update', 'delete', 'test']],
  ]

  it.each(composed)('%s 的每一种都有中文名，而且互不相同', (prefix, kinds) => {
    const labels = kinds.map((kind) => formatAuditAction(`${prefix}.${kind}`))
    for (const label of labels) {
      expect(label).toMatch(/\p{Script=Han}/u)
      expect(label).not.toContain(prefix)
    }
    expect(new Set(labels).size).toBe(kinds.length)
  })

  it('计划项的处理不叫成“配置项”', () => {
    expect(formatAuditAction('delivery.item.reconcile')).toBe('核对计划项')
  })

  it.each(['incident', 'k8s', 'site', 'sso', 'menu'])('对象类型 %s 有中文名', (type) => {
    expect(formatAuditResourceType(type)).toMatch(/\p{Script=Han}/u)
  })
})
