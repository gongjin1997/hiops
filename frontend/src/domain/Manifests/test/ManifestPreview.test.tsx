import { act, fireEvent, screen, waitFor } from '@testing-library/react'
import { expect, it } from 'vitest'

import { mountEnv, refuse } from '@/testing/env'
import L from '../messages.json'
import { ManifestPreview } from '../ManifestPreview'

const service = 'web + 批次'
const path = '/k8s/manifests/erp/' + encodeURIComponent(service) + '/preview'
const answer = {
  objects: [
    {
      kind: 'Deployment',
      name: 'app',
      namespace: 'test',
      replicas: 0,
      images: ['init:1', 'web:2'],
    },
    { kind: 'Service', name: 'svc', namespace: 'test', images: [] },
  ],
  warnings: [
    { code: 'IMAGE_ARTIFACT_UNMATCHED', objectIndex: 0, imageIndex: 1, message: '核对镜像' },
  ],
  renderDigest: 'a'.repeat(64),
  effectiveSpec: { memory: '32Mi' },
  redactedContent: '已脱敏',
}
const versions = [
  { id: 'v1', product: 'test', version: '1.2', name: '' },
  { id: 'v2', product: 'test', version: '1.3', name: '' },
]
function Page() {
  return (
    <ManifestPreview
      env="lab"
      service={{ product: 'erp', serviceName: service }}
      revisionId="r"
      sourceVersionId="v2"
      namespace="test"
    />
  )
}
const mount = (reply: unknown, routes: Record<string, unknown> = {}, extra: string[] = []) =>
  mountEnv({
    page: Page,
    at: 'config',
    perms: ['delivery.project:read', 'delivery.param:read', 'config.file:read', ...extra],
    routes: {
      [path + '/versions']: { items: versions },
      [path + '/snapshots']: { items: [] },
      ['POST ' + path]: reply,
      ...routes,
    },
  })
const run = async () => {
  const button = await screen.findByRole<HTMLButtonElement>('button', { name: L.render })
  await waitFor(() => expect(button.disabled).toBe(false))
  fireEvent.click(button)
}
const namespace = (value: string) =>
  fireEvent.change(screen.getByLabelText(L.namespace), { target: { value } })

it('默认用修订来自的产品版本；点预览才渲染，写明副本数和对不上的镜像', async () => {
  const { writes } = mount(answer)
  await screen.findByText(L.hint)
  expect(writes()).toEqual([])
  await run()
  await screen.findByText(L.digest)
  expect(writes()).toEqual([
    {
      method: 'POST',
      path,
      body: { revisionId: 'r', versionId: 'v2', paramsRef: 'current', namespace: 'test' },
    },
  ])
  expect(screen.getByText('0')).toBeTruthy()
  expect(screen.getByText(L.unmatched).parentElement?.parentElement?.textContent).toBe(
    'web:2' + L.unmatched,
  )
})

it('改了条件就清掉上一次的结果，迟到的结果也不再显示', async () => {
  let finish!: (value: Response) => void
  const slow = new Promise<Response>((resolve) => {
    finish = resolve
  })
  let n = 0
  mount(() => (++n === 1 ? answer : slow))
  await run()
  await screen.findByText(L.digest)
  namespace('manual')
  expect(screen.queryByText(L.digest)).toBeNull()
  await run()
  namespace('other')
  await act(async () => {
    finish(Response.json(answer))
    await slow
  })
  expect(screen.queryByText(L.digest)).toBeNull()
  expect(screen.getByText(L.hint)).toBeTruthy()
})

it('缺参数时逐个写出原文的行和列', async () => {
  mount(
    Response.json(
      {
        error: {
          code: 'VALIDATION_FAILED',
          message: '缺参数',
          details: {
            missingParameters: [
              { name: 'APP_PORT', line: 3, column: 2 },
              { name: 'APP_PORT', line: 3, column: 15 },
            ],
          },
        },
      },
      { status: 422 },
    ),
  )
  await run()
  const alert = await screen.findByRole('alert')
  expect(alert.textContent).toContain('原文第 3 行，第 2 列')
  expect(alert.textContent).toContain('原文第 3 行，第 15 列')
  expect(screen.getAllByText('${APP_PORT}')).toHaveLength(2)
})

it('再次预览被拒时，不留着上一次的结果', async () => {
  let n = 0
  mount(() => (++n === 1 ? answer : refuse(403, '已失去权限')))
  await run()
  await screen.findByText(L.digest)
  await run()
  await screen.findByText(/已失去权限/)
  expect(screen.queryByText(L.digest)).toBeNull()
  expect(screen.queryByText('app')).toBeNull()
})

it.each([
  ['unconfigured', false, '本环境未登记容器集群'],
  ['environment', false, '本环境的容器集群未启用'],
  ['environment', true, '集群上次连接测试失败'],
] as const)('集群状态 %s %s 只提示，不影响渲染', async (source, enabled, reason) => {
  mount(
    answer,
    {
      '/integrations/k8s_cluster': {
        scope: 'lab',
        kind: 'k8s_cluster',
        source,
        enabled,
        configured: enabled,
        status: 'test_failed',
        config: { namespace: 'team' },
      },
    },
    ['system.environment:read'],
  )
  await screen.findByText(new RegExp(reason))
  expect(screen.getByRole('link', { name: '管理集群' }).getAttribute('href')).toBe(
    '/console/admin/environments/lab/k8s',
  )
  if (enabled) expect(screen.getByPlaceholderText('team')).toBeTruthy()
  await run()
  await screen.findByText(L.digest)
})
