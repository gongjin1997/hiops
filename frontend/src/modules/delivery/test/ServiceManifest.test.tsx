import { fireEvent, screen, waitFor } from '@testing-library/react'
import { it, expect, vi } from 'vitest'
import { mountEnv } from '@/testing/env'
import { useState } from 'react'
import { Button } from '@/kit'
import { useServiceManifest } from '../sections/ServiceManifest'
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
const permission = ['config.file:read', 'config.file:write']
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
const detail = '/system/product-versions/v2'
const digest = 'a'.repeat(64)
const mount = <T extends { id: string; content: string }>(
  items: T[],
  perms = permission,
  frozen = false,
) =>
  mountEnv({
    page: function Page() {
      const [card, setCard] = useState(false)
      const [version, change] = useState('v2')
      const row = { service: 'orders', version }
      const manifest = useServiceManifest({
        env: 'lab',
        product: 'erp',
        rows: [row],
        target: (r) => r,
        readOnly: frozen,
      })
      return (
        <>
          <Button onClick={() => setCard(!card)}>换排</Button>
          <Button onClick={() => change(version === 'v2' ? 'v3' : 'v2')}>切换版本</Button>
          <div key={String(card)}>{manifest.button(row)}</div>
          {manifest.dialog}
        </>
      )
    },
    at: 'delivery/projects/one/precheck',
    perms,
    routes: {
      [revisions]: {
        items: items.map((r) => ({ ...r, sizeBytes: r.content.length, content: undefined })),
      },
      ...Object.fromEntries(
        items.map((row) => [
          revisions + '/' + row.id + '/content',
          () => new Response(row.content),
        ]),
      ),
      [detail]: {
        id: 'v2',
        product: 'erp',
        files: [
          { serviceName: 'api', kind: 'container_manifest', sha256: 'b'.repeat(64) },
          { serviceName: 'orders', kind: 'sql', sha256: 'c'.repeat(64) },
          { serviceName: 'orders', kind: 'container_manifest', sha256: digest },
        ],
      },
    },
  })
const adopt = msg.config.files.manifests.adopt
const review = async () =>
  fireEvent.click(await screen.findByRole('button', { name: L.reviewManifest }))

it('无需访问集群，在工程内核对并采用选定版本的提议', async () => {
  const { reads, writes } = mount([other, target, current])
  expect(reads(revisions)).toBe(0)
  await review()
  await screen.findByText('custom → orders-v2')
  expect(reads(cluster) + reads(detail)).toBe(0)
  expect(screen.queryByText(/other-version/)).toBeNull()
  expect(writes()).toHaveLength(0)
  fireEvent.click(screen.getByRole('button', { name: adopt }))
  await waitFor(() => expect(writes().map((c) => c.path)).toEqual([revisions + '/new/adopt']))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(screen.getByRole('button', { name: L.reviewManifest })).toBeTruthy()
})

it('两个版本共用同一份待确认清单时按本产品、服务和文件摘要核对', async () => {
  const { reads, writes } = mount([
    { ...other, contentSha256: 'b'.repeat(64) },
    { ...other, contentSha256: 'c'.repeat(64) },
    { ...other, id: 'shared', contentSha256: digest, content: 'identical' },
    current,
  ])
  await review()
  await screen.findByText('custom → identical')
  expect(reads(detail)).toBe(1)
  expect(screen.queryByText(/other-version/)).toBeNull()
  fireEvent.click(screen.getByRole('button', { name: adopt }))
  await waitFor(() => expect(writes().map((c) => c.path)).toEqual([revisions + '/shared/adopt']))
})

it('现场已忽略的提议不因其他版本内容相同而重新推荐', async () => {
  const { reads } = mount([
    { ...other, contentSha256: digest },
    { ...target, status: 'ignored', contentSha256: digest },
    current,
  ])
  await review()
  await screen.findByText('custom')
  expect(reads(detail)).toBe(0)
  expect(screen.queryByRole('button', { name: adopt })).toBeNull()
})

it.each([true, false])('首次提议可读，工程冻结或没有写权限时不提供采用操作 %s', async (frozen) => {
  const { writes } = mount([target], frozen ? permission : permission.slice(0, 1), frozen)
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

it('入口随表格换排重建后保留清单，切换产品版本后关闭且不重新出现', async () => {
  const view = mount([target, other])
  const relayout = screen.getByRole('button', { name: '换排' })
  const next = screen.getByRole('button', { name: '切换版本' })
  await review()
  const body = await screen.findByText('orders-v2')
  fireEvent.click(relayout)
  expect(screen.getByText('orders-v2')).toBe(body)
  expect(view.reads(revisions)).toBe(1)
  fireEvent.click(next)
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  fireEvent.click(next)
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(view.writes()).toHaveLength(0)
})

it('失去清单访问权后关闭窗口，恢复授权须重新选择', async () => {
  const view = mount([target])
  await review()
  await screen.findByText('orders-v2')
  view.grant([])
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  view.grant(permission)
  expect(await screen.findByRole('button', { name: L.reviewManifest })).toBeTruthy()
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(view.writes()).toHaveLength(0)
})
