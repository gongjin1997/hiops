import { fireEvent, screen, waitFor } from '@testing-library/react'
import { it, expect, vi } from 'vitest'
import { mountEnv } from '@/testing/env'
import { ServiceManifest } from '../sections/ServiceManifest'
import L from '../planMessages.json'
import { msg } from '@/i18n'

vi.mock('@/domain/Code/Code', () => ({
  DiffViewer: ({ before, after }: { before: string; after: string }) => (
    <pre>{before + ' → ' + after}</pre>
  ),
  CodeViewer: ({ value }: { value: string }) => <pre>{value}</pre>,
}))

const cluster = '/integrations/k8s_cluster'
const revisions = '/k8s/manifests/erp/orders/revisions'
const permission = ['config.file:read', 'env.settings:read', 'config.file:write']
const env = { product: 'erp', envId: 'lab', serviceName: 'orders' }
const target = {
  ...env,
  id: 'new',
  sourceVersionId: 'v2',
  status: 'pending',
  revision: 3,
  content: 'orders-v2',
}
const current = {
  ...env,
  id: 'live',
  sourceVersionId: 'v1',
  status: 'active',
  revision: 2,
  content: 'custom',
}
const other = {
  ...target,
  id: 'other',
  sourceVersionId: 'v3',
  revision: 4,
  content: 'other-version',
}
const mount = (items: unknown[], perms = permission, frozen = false) =>
  mountEnv({
    page: () => (
      <ServiceManifest product="erp" env="lab" version="v2" service="orders" readOnly={frozen} />
    ),
    at: 'delivery/projects/one/precheck',
    perms,
    routes: {
      [cluster]: {
        scope: 'lab',
        kind: 'k8s_cluster',
        source: 'environment',
        enabled: true,
        configured: true,
      },
      [revisions]: { items },
    },
  })
const adopt = msg.config.files.manifests.adopt
const review = async () =>
  fireEvent.click(await screen.findByRole('button', { name: L.reviewManifest }))

it('在工程内核对选定版本的清单差异并明确采用，保留原页面', async () => {
  const { reads, writes } = mount([other, target, current])
  expect(reads(revisions)).toBe(0)
  await review()
  await screen.findByText('custom → orders-v2')
  expect(screen.queryByText(/other-version/)).toBeNull()
  expect(writes()).toHaveLength(0)
  fireEvent.click(screen.getByRole('button', { name: adopt }))
  await waitFor(() => expect(writes().map((c) => c.path)).toEqual([revisions + '/new/adopt']))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(screen.getByRole('button', { name: L.reviewManifest })).toBeTruthy()
})

it.each([true, false])('首次提议可读，工程冻结或没有写权限时不提供采用操作 %s', async (frozen) => {
  const { writes } = mount([target], frozen ? permission : permission.slice(0, 2), frozen)
  await review()
  await screen.findByText('orders-v2')
  expect(screen.queryByRole('button', { name: adopt })).toBeNull()
  expect(writes()).toHaveLength(0)
})
it('别的版本、环境或服务的同名提议不能代替所选目标', async () => {
  mount([
    other,
    { ...target, product: 'finance' },
    { ...target, envId: 'next' },
    { ...target, serviceName: 'api' },
    current,
  ])
  await review()
  await screen.findByText('custom')
  expect(screen.queryByText(/orders-v2|other-version/)).toBeNull()
  expect(screen.queryByRole('button', { name: adopt })).toBeNull()
})
it('缺少清单权限时不加载集群和清单', () => {
  const { reads } = mount([], [])
  expect(screen.queryByRole('button', { name: L.reviewManifest })).toBeNull()
  expect(reads(cluster) + reads(revisions)).toBe(0)
})
