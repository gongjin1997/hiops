import { uploadResponse } from '@/testing/upload'
import { webcrypto } from 'node:crypto'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import { TestShell } from '@/testing/shell'
import { createMemoryRouter, RouterProvider } from '@/lib/router'
import { authKeys } from '@/lib/auth'
import { envKeys } from '@/lib/env'
import { Component as ReleaseRoutes } from '../../../routes'
import { DeployFields } from '../Fields'
import type { ReleaseInput } from '../../api'
import { MAX_RELEASE_NODES } from '../../nodeLimit'
import { ConfirmProvider } from '@/kit'
import { useState } from 'react'

const ALL_PERMS = [
  'env.settings:read',
  'deploy.record:read',
  'release.release:execute',
  'ops.record:read',
  'ops.software:write',
  'config.file:read',
  'config.file:write',
  'node.agent:read',
  'flow.workflow:read',
  'flow.workflow:write',
  'flow.workflow:execute',
  'flow.schedule:write',
  'deploy.template:read',
  'deploy.template:write',
]

const ART = {
  id: 'art-1',
  name: 'demo-app',
  version: '1.0.0',
  filename: 'demo-app.bin',
  size: 16,
  sha256: 'a'.repeat(64),
  createdBy: 'operator',
  createdAt: '2026-12-18T00:00:00Z',
}
const CFG = {
  id: 'cfg-1',
  versionId: 'cfg-v1',
  name: 'app-conf',
  application: 'app-demo',
  version: 1,
  content: 'port=8080\n',
}
const NODE = {
  id: 'node-1',
  projectId: 'lab',
  name: 'node-a',
  address: '10.0.0.11',
  status: 'online',
  disabledAt: null,
}
const DEPLOY_TPL = {
  id: 'tpl-deploy',
  name: '发布编排模板',
  revision: 1,
  createdAt: '2026-12-18T00:00:00Z',
  spec: {
    name: '发布编排模板',
    steps: [
      {
        key: 'deploy',
        kind: 'deploy',
        after: [],
        release: {
          name: '默认子发布',
          application: 'app-demo',
          artifactId: ART.id,
          configVersionId: CFG.versionId,
          nodeIds: [NODE.id],
        },
      },
    ],
  },
}

function createTestClient() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  client.setQueryData(authKeys.navigation('lab'), {
    environmentId: 'lab',
    permissions: ALL_PERMS,
    envPermissions: ALL_PERMS,
  })
  client.setQueryData(authKeys.me, {
    user: { id: 'operator', username: 'operator', name: '测试员' },
  })
  client.setQueryData(envKeys.list, [{ id: 'lab', name: '隔离环境', level: 'operate' }])
  return client
}

function mountRoutes(initialPath: string, onPost: (pathname: string, body: unknown) => Response) {
  const client = createTestClient()
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: string | URL, init?: RequestInit) => {
      const url = new URL(String(input), 'http://localhost')
      const method = (init?.method ?? 'GET').toUpperCase()
      const part = uploadResponse(url.pathname, init)
      if (part) return part
      if (method === 'POST') {
        const body =
          init?.body && typeof init.body === 'string' ? JSON.parse(init.body) : init?.body
        return onPost(url.pathname, body)
      }
      if (url.pathname === '/api/v1/bootstrap')
        return Response.json({ site: { timezone: 'Asia/Shanghai' } })
      if (url.pathname.endsWith('/workflows/template-options'))
        return Response.json({
          items: [
            {
              id: 'tpl-deploy:1',
              template: DEPLOY_TPL.id,
              name: DEPLOY_TPL.name,
              revision: 1,
              stepCount: 1,
              waitsForAcceptance: false,
            },
          ],
        })
      if (url.pathname.endsWith('/workflows/templates/tpl-deploy/revisions/1'))
        return Response.json(DEPLOY_TPL)
      if (url.pathname.endsWith('/workflows'))
        return Response.json({
          templates: [
            {
              id: DEPLOY_TPL.id,
              name: DEPLOY_TPL.name,
              revision: 1,
              stepCount: DEPLOY_TPL.spec.steps.length,
              createdAt: DEPLOY_TPL.createdAt,
            },
          ],
          latestRuns: [],
        })
      if (url.pathname.endsWith('/schedules')) return Response.json({ items: [], total: 0 })
      if (url.pathname.endsWith('/deploy/records')) return Response.json({ items: [] })
      if (url.pathname.endsWith('/applications'))
        return Response.json({ items: [{ id: 'app-demo', name: '示例应用' }], nextCursor: '' })
      if (url.pathname.endsWith('/artifacts')) return Response.json({ items: [ART] })
      if (url.pathname.endsWith('/config-center/files')) return Response.json({ items: [CFG] })
      if (url.pathname.endsWith('/nodes')) return Response.json({ items: [NODE] })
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
    [{ path: '/console/env/:env/apps/*', element: <ReleaseRoutes /> }],
    { initialEntries: [initialPath] },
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
}

async function pickOption(
  dialog: ReturnType<typeof within>,
  comboRegex: RegExp,
  optionRegex: RegExp,
) {
  const combo = dialog.getByRole('combobox', { name: comboRegex }) as HTMLInputElement
  await waitFor(() => expect(combo.disabled).toBe(false))
  fireEvent.mouseDown(combo)
  const opts = await screen.findAllByText(optionRegex)
  fireEvent.click(opts[opts.length - 1])
}

beforeEach(() => {
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
  vi.setSystemTime(new Date('2027-01-03T10:05:00Z'))
})

afterEach(() => {
  cleanup()
  vi.useRealTimers()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

describe('P5-24 G05 新版应用部署与发布管理页面嵌套 422 定位、聚焦与保稿', () => {
  it.each([false, true])(
    '定时任务保留绑定错误和草稿，任务名称错误优先聚焦 %s',
    async (nameInvalid) => {
      const writes: unknown[] = []
      mountRoutes('/console/env/lab/apps/workflows/schedules', (pathname, body) => {
        writes.push({ pathname, body })
        return Response.json(
          {
            error: {
              code: 'VALIDATION_FAILED',
              message: '以下目标主机已停用',
              details: {
                fields: [
                  { field: 'bindings.deploy.nodeIds', message: '目标节点 node-1 已停用' },
                  ...(nameInvalid ? [{ field: 'name', message: '任务名称已占用' }] : []),
                ],
              },
            },
          },
          { status: 422 },
        )
      })

      fireEvent.click((await screen.findAllByRole('button', { name: '新建定时任务' }))[0])
      const dialog = within(await screen.findByRole('dialog'))
      const nameInput = dialog.getByLabelText(/任务名称/) as HTMLInputElement
      fireEvent.change(nameInput, { target: { value: '嵌套绑定保留草稿' } })
      await pickOption(dialog, /编排模板/, /发布编排模板 · 修订 1/)

      const deployBox = await dialog.findByRole('group', { name: 'deploy' })
      await waitFor(() =>
        expect(within(deployBox).getByRole('checkbox', { name: /覆盖.*节点/ })).toBeTruthy(),
      )
      fireEvent.click(within(deployBox).getByRole('checkbox', { name: /覆盖.*节点/ }))

      fireEvent.click(dialog.getByRole('button', { name: '创建' }))

      expect(await within(deployBox).findByText('目标节点 node-1 已停用')).toBeTruthy()
      expect(writes).toHaveLength(1)
      expect(nameInput.value).toBe('嵌套绑定保留草稿')
      if (nameInvalid) {
        expect(await dialog.findByText('任务名称已占用')).toBeTruthy()
        await waitFor(() => expect(document.activeElement).toBe(nameInput))
        return
      }
      await waitFor(() => {
        const nodeField = deployBox.querySelector('[data-field="nodeIds"]')
        expect(nodeField?.contains(document.activeElement)).toBe(true)
      })
    },
  )

  it('编排流程新路由收到 spec.steps[0].release.name 422 时在新版 FormGroup 部署步骤名称下标红、聚焦并保留草稿', async () => {
    const writes: unknown[] = []
    mountRoutes('/console/env/lab/apps/workflows', (pathname, body) => {
      writes.push({ pathname, body })
      return Response.json(
        {
          error: {
            code: 'VALIDATION_FAILED',
            message: '请求参数校验失败',
            details: {
              fields: [
                {
                  field: 'spec.steps[0].release.name',
                  message: '请填写发布名称（不超过 160 字节）',
                },
              ],
            },
          },
        },
        { status: 422 },
      )
    })

    fireEvent.click(await screen.findByRole('button', { name: '新建编排模板' }))
    const dialog = within(await screen.findByRole('dialog'))
    const tplName = dialog.getByLabelText('模板名称') as HTMLInputElement
    fireEvent.change(tplName, { target: { value: '嵌套编排草稿' } })
    await pickOption(dialog, /步骤类型/, /软件发布/)

    const stepGroup = dialog.getByRole('group', { name: /step-1/ })
    expect(stepGroup.tagName).toBe('SECTION')
    const deploySection = within(stepGroup)
      .getByLabelText('发布名称')
      .closest('[data-deploy="0"]') as HTMLElement
    expect(deploySection).toBeTruthy()
    const childName = within(deploySection).getByLabelText('发布名称') as HTMLInputElement
    fireEvent.change(childName, { target: { value: '子发布草稿名称' } })
    await pickOption(within(deploySection), /应用/, /示例应用/)
    await pickOption(within(deploySection), /制品/, /demo-app/)
    await pickOption(within(deploySection), /配置/, /app-conf/)
    await pickOption(within(deploySection), /节点/, /node-a/)

    fireEvent.click(dialog.getByRole('button', { name: '创建' }))

    expect(await within(deploySection).findByText('请填写发布名称（不超过 160 字节）')).toBeTruthy()
    expect(writes).toHaveLength(1)
    expect(tplName.value).toBe('嵌套编排草稿')
    expect(childName.value).toBe('子发布草稿名称')
    await waitFor(() => expect(document.activeElement).toBe(childName))
  })

  it('编排流程新路由收到 spec.name 422 时在模板名称下标红、聚焦并保留草稿', async () => {
    mountRoutes('/console/env/lab/apps/workflows', () =>
      Response.json(
        {
          error: {
            code: 'VALIDATION_FAILED',
            message: '请求参数校验失败',
            details: {
              fields: [{ field: 'spec.name', message: '请填写有效的模板名称' }],
            },
          },
        },
        { status: 422 },
      ),
    )

    fireEvent.click(await screen.findByRole('button', { name: '新建编排模板' }))
    const dialog = within(await screen.findByRole('dialog'))
    const tplName = dialog.getByLabelText('模板名称') as HTMLInputElement
    fireEvent.change(tplName, { target: { value: '保留的非法名称草稿' } })
    fireEvent.click(dialog.getByRole('button', { name: '创建' }))

    expect(await dialog.findByText('请填写有效的模板名称')).toBeTruthy()
    expect(tplName.value).toBe('保留的非法名称草稿')
    await waitFor(() => expect(document.activeElement).toBe(tplName))
  })

  it('编排流程 R-08 启动运行收到 bindings.deploy.nodeIds 422 时在步骤字段下标红、聚焦并保留草稿', async () => {
    const writes: unknown[] = []
    mountRoutes('/console/env/lab/apps/workflows', (pathname, body) => {
      writes.push({ pathname, body })
      return Response.json(
        {
          error: {
            code: 'VALIDATION_FAILED',
            message: '目标主机已停用',
            details: {
              fields: [
                { field: 'bindings.removed', message: '已移除的步骤仍有参数' },
                { field: 'bindings.deploy.unknown', message: '请重新选择发布参数' },
                { field: 'bindings.deploy.nodeIds', message: '覆盖目标节点已停用' },
              ],
            },
          },
        },
        { status: 422 },
      )
    })

    await screen.findByText('发布编排模板')
    fireEvent.click(screen.getByRole('button', { name: '启动运行' }))
    const dialog = within(await screen.findByRole('dialog'))
    const deployBox = await dialog.findByRole('group', { name: 'deploy' })
    await waitFor(() =>
      expect(within(deployBox).getByRole('checkbox', { name: /覆盖.*节点/ })).toBeTruthy(),
    )
    fireEvent.click(within(deployBox).getByRole('checkbox', { name: /覆盖.*节点/ }))

    fireEvent.click(dialog.getByRole('button', { name: '启动运行' }))
    expect(await within(deployBox).findByText('覆盖目标节点已停用')).toBeTruthy()
    expect(dialog.getByText('已移除的步骤仍有参数')).toBeTruthy()
    expect(within(deployBox).getByText('请重新选择发布参数')).toBeTruthy()
    expect(writes).toHaveLength(1)
    await waitFor(() => {
      const nodeField = deployBox.querySelector('[data-field="nodeIds"]')
      expect(nodeField?.contains(document.activeElement)).toBe(true)
    })
  })

  it('编排模板编辑器拦截重复步骤标识、缺失前置步骤和循环依赖并聚焦出错字段', async () => {
    const writes: unknown[] = []
    mountRoutes('/console/env/lab/apps/workflows', (pathname, body) => {
      writes.push({ pathname, body })
      return Response.json({ id: 'unexpected', revision: 1 }, { status: 201 })
    })

    fireEvent.click(await screen.findByRole('button', { name: '新建编排模板' }))
    const dialog = within(await screen.findByRole('dialog'))
    fireEvent.change(dialog.getByLabelText('模板名称'), { target: { value: '依赖校验模板' } })
    fireEvent.click(dialog.getByRole('button', { name: '添加步骤' }))

    // 1. 重复步骤标识：阻止提交并聚焦第二个冲突步骤
    const keyInputs = dialog.getAllByLabelText('步骤标识') as HTMLInputElement[]
    fireEvent.change(keyInputs[1], { target: { value: 'step-1' } })
    fireEvent.click(dialog.getByRole('button', { name: '创建' }))
    expect(await dialog.findByText(/不能重复、缺失或引用自身/)).toBeTruthy()
    expect(writes).toHaveLength(0)
    await waitFor(() => expect(document.activeElement).toBe(keyInputs[1]))

    // 2. 修正标识并构造环（step-1 -> step-2 -> step-1）：展示环检测错误且不提交
    fireEvent.change(keyInputs[1], { target: { value: 'step-2' } })
    const afterCombos = dialog.getAllByRole('combobox', { name: '前置步骤' })
    fireEvent.mouseDown(afterCombos[0])
    fireEvent.click((await screen.findAllByText('step-2')).at(-1)!)
    fireEvent.mouseDown(afterCombos[1])
    fireEvent.click((await screen.findAllByText('step-1')).at(-1)!)
    expect(await dialog.findByText(/步骤依赖存在循环/)).toBeTruthy()
    fireEvent.click(dialog.getByRole('button', { name: '创建' }))
    expect(writes).toHaveLength(0)
  })

  it('DeployFields 节点上限对齐 MAX_RELEASE_NODES（1000），可突破旧 100 节点硬编码并选择第 101 台', async () => {
    expect(MAX_RELEASE_NODES).toBe(1000)
    const manyNodes = Array.from({ length: 101 }, (_, i) => ({
      id: `node-${i + 1}`,
      projectId: 'lab',
      name: `host-${i + 1}`,
      address: `10.0.1.${i + 1}`,
      status: 'online',
      disabledAt: null,
    }))
    const client = createTestClient()
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: string | URL) => {
        const url = new URL(String(input), 'http://localhost')
        if (url.pathname.endsWith('/applications'))
          return Response.json({ items: [{ id: 'app-demo', name: '示例应用' }], nextCursor: '' })
        if (url.pathname.endsWith('/artifacts')) return Response.json({ items: [ART] })
        if (url.pathname.endsWith('/config-center/files')) return Response.json({ items: [CFG] })
        if (url.pathname.endsWith('/nodes')) return Response.json({ items: manyNodes })
        throw new Error(`unexpected fetch: ${url.pathname}`)
      }),
    )

    let latestNodes: string[] = []
    function Harness() {
      const [val, setVal] = useState<ReleaseInput>({
        name: '千节点校验',
        application: 'app-demo',
        artifactId: ART.id,
        configVersionId: CFG.versionId,
        nodeIds: manyNodes.slice(0, 100).map((n) => n.id),
      })
      return (
        <DeployFields
          session={{
            env: 'lab',
            key: 'k1',
            write: true,
            execute: true,
            read: true,
            deploy: true,
            software: true,
            runSoftware: true,
            schedule: true,
          }}
          value={val}
          busy={false}
          change={(next) => {
            latestNodes = next.nodeIds
            setVal(next)
          }}
        />
      )
    }

    render(
      <QueryClientProvider client={client}>
        <Harness />
      </QueryClientProvider>,
    )

    const nodeCombo = screen.getByRole('combobox', { name: /目标节点|节点/ }) as HTMLInputElement
    await waitFor(() => expect(nodeCombo.disabled).toBe(false))
    fireEvent.mouseDown(nodeCombo)
    fireEvent.change(nodeCombo, { target: { value: 'host-101' } })
    const opt101 = await screen.findByText(/host-101 · node-101/)
    fireEvent.click(opt101)
    await waitFor(() => expect(latestNodes).toHaveLength(101))
    expect(latestNodes).toContain('node-101')
  })

  it('发布抽屉内就地上传软件包 校验 UTF-8 字节上限并在服务端 422 时标红、聚焦、保稿', async () => {
    vi.stubGlobal('crypto', webcrypto)
    const uploads: string[] = []
    mountRoutes('/console/env/lab/apps/records', (pathname) => {
      uploads.push(pathname)
      return Response.json(
        {
          error: {
            code: 'VALIDATION_FAILED',
            message: '请求参数校验失败',
            details: {
              fields: [{ field: 'name', message: '服务端拒绝该软件名称' }],
            },
          },
        },
        { status: 422 },
      )
    })

    fireEvent.click(await screen.findByRole('button', { name: '快速发布' }))
    const relDialog = within(await screen.findByRole('dialog'))
    const uploadBtn = relDialog.getByRole('button', { name: '上传制品' })
    await waitFor(() => expect((uploadBtn as HTMLButtonElement).disabled).toBe(false))
    fireEvent.click(uploadBtn)

    const dialogs = await screen.findAllByRole('dialog')
    const uploadDlg = within(dialogs[dialogs.length - 1])
    const nameInput = uploadDlg.getByLabelText('软件名称') as HTMLInputElement
    const versionInput = uploadDlg.getByLabelText('版本号') as HTMLInputElement
    const fileInput = dialogs[dialogs.length - 1].querySelector(
      'input[type="file"]',
    ) as HTMLInputElement

    const longName = '制'.repeat(60)
    fireEvent.change(nameInput, { target: { value: longName } })
    fireEvent.change(versionInput, { target: { value: '1.0.0' } })
    const pkg = new File(['demo-bytes'], 'demo-pkg.tar.gz', { type: 'application/gzip' })
    Object.defineProperty(pkg, 'arrayBuffer', {
      value: async () => new TextEncoder().encode('demo-bytes').buffer,
    })
    fireEvent.change(fileInput, { target: { files: [pkg] } })

    await uploadDlg.findByText('待上传')
    const submitButtons = uploadDlg.getAllByRole('button', { name: '上传' })
    fireEvent.click(submitButtons[submitButtons.length - 1])

    expect(await uploadDlg.findByText('请填写软件名称，最多 128 字节。')).toBeTruthy()
    expect(uploads).toHaveLength(0)
    expect(nameInput.value).toBe(longName)
    await waitFor(() => expect(document.activeElement).toBe(nameInput))

    // 改为合法字节长度后提交，触发真实服务端 422 字段定位与解禁聚焦
    fireEvent.change(nameInput, { target: { value: 'demo-valid' } })
    fireEvent.click(submitButtons[submitButtons.length - 1])

    expect(await uploadDlg.findByText('服务端拒绝该软件名称')).toBeTruthy()
    expect(uploads).toEqual(['/api/v1/environments/lab/artifacts'])
    expect(nameInput.value).toBe('demo-valid')
    expect(versionInput.value).toBe('1.0.0')
    await waitFor(() => {
      expect(nameInput.disabled).toBe(false)
      expect(document.activeElement).toBe(nameInput)
    })
  })

  it('发布抽屉收到 packageFormat 422 时通过 fieldMap 标红到制品字段、聚焦并保留草稿', async () => {
    const writes: unknown[] = []
    mountRoutes('/console/env/lab/apps/records', (pathname, body) => {
      writes.push({ pathname, body })
      return Response.json(
        {
          error: {
            code: 'VALIDATION_FAILED',
            message: '请求参数校验失败',
            details: {
              fields: [{ field: 'packageFormat', message: '制品封装格式与当前环境不兼容' }],
            },
          },
        },
        { status: 422 },
      )
    })

    fireEvent.click(await screen.findByRole('button', { name: '快速发布' }))
    const dialog = within(await screen.findByRole('dialog'))
    const nameInput = dialog.getByLabelText('发布名称') as HTMLInputElement
    fireEvent.change(nameInput, { target: { value: '保留草稿发布单' } })
    await pickOption(dialog, /应用/, /示例应用/)
    await pickOption(dialog, /软件制品|制品/, /demo-app/)
    await pickOption(dialog, /配置文件|配置$/, /app-conf/)
    await pickOption(dialog, /配置版本/, /v1/)
    await pickOption(dialog, /目标节点|节点/, /node-a/)

    fireEvent.click(dialog.getByRole('button', { name: /提交发布|保存|创建|发布/ }))

    expect(await dialog.findByText('制品封装格式与当前环境不兼容')).toBeTruthy()
    expect(writes).toHaveLength(1)
    expect(nameInput.value).toBe('保留草稿发布单')
    await waitFor(() => {
      const artifactCombo = dialog.getByRole('combobox', {
        name: /软件制品|制品/,
      }) as HTMLInputElement
      expect(artifactCombo.disabled).toBe(false)
      expect(document.activeElement).toBe(artifactCombo)
    })
  })
})
