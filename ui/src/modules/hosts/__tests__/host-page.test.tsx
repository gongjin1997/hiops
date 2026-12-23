import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, it } from 'vitest'
import { fail, makeHost, makeMe, openApp } from '@/test/platform'
import type { HostDetail, HostRun } from '@/types/api'

const GB = 2 ** 30
const run = (over: Partial<HostRun>): HostRun => ({
  id: 'r1',
  installId: 'i1',
  name: '搜索',
  action: 'install',
  version: '8.1',
  oldVersion: '',
  status: 'success',
  createdBy: 'wang',
  createdAt: 1_700_000_000_000,
  finishedAt: 1_700_000_065_000,
  ...over,
})
const detail = (over: Partial<HostDetail> = {}): HostDetail => ({
  ...makeHost('h1'),
  software: [],
  runs: [],
  ...over,
})

it('装了什么、做过什么都点得开；磁盘快满的看得出来', async () => {
  const h = detail({
    installs: [{ id: 'i1', name: '搜索', package: 'es' }],
    software: [
      {
        id: 'i1',
        env: 'e1',
        name: '搜索',
        package: 'es',
        title: 'Elasticsearch',
        kind: 'base',
        version: '8.2',
        status: 'unhealthy',
        checkedAt: 1,
        action: 'check',
        target: '8.2',
        latest: '',
        hosts: ['node-1'],
        address: '',
        outdated: false,
        createdBy: 'wang',
        createdAt: 1,
        updatedAt: 1,
        removedAt: null,
      },
    ],
    runs: [
      run({
        id: 'r2',
        action: 'upgrade',
        oldVersion: '8.1',
        version: '8.2',
        status: 'failed',
        finishedAt: null,
      }),
      run({}),
    ],
  })
  h.facts.ips = ['10.0.0.1', '192.168.1.5']
  h.facts.disks = [{ path: '/data', total: 100 * GB, free: 5 * GB }]
  await openApp('/hosts/h1', { '/hosts/h1': h })
  expect(await screen.findByText('Elasticsearch 8.2')).toBeInTheDocument()
  expect(screen.getByText('检查没过')).toBeInTheDocument()
  expect(screen.getByRole('link', { name: '搜索 升级 8.1 → 8.2' })).toHaveAttribute(
    'href',
    '/installs/i1?run=r2',
  )
  expect(screen.getByText('1 分 5 秒')).toBeInTheDocument()
  expect(screen.getByText('192.168.1.5')).toBeInTheDocument()
  expect(screen.getByText('剩 5 GB，共 100 GB')).toBeInTheDocument()
})

it('空的机器说清楚没有；删掉以后回到列表', async () => {
  const calls = await openApp('/hosts/h1', { '/hosts/h1': detail() })
  expect(await screen.findByText('还没有装东西')).toBeInTheDocument()
  await userEvent.click(screen.getByRole('button', { name: '更多操作' }))
  await userEvent.click(await screen.findByRole('menuitem', { name: '删除' }))
  const ask = within(await screen.findByRole('alertdialog'))
  await userEvent.click(ask.getByRole('button', { name: '删除' }))
  await waitFor(() => expect(window.location.pathname).toBe('/hosts'))
  expect(calls).toEqual([{ method: 'DELETE', url: '/hosts/h1', body: undefined }])
})

it('只读的人看得到，不能改；机器没了说清楚', async () => {
  await openApp('/hosts/h1', { '/hosts/h1': detail() }, makeMe('viewer'))
  await screen.findByText('还没有装东西')
  expect(screen.queryByRole('button', { name: '修改' })).toBeNull()
})

it('删掉的机器说清楚', async () => {
  await openApp('/hosts/h9', { '/hosts/h9': fail(404, '没有这个主机，可能已经删掉了') })
  expect(await screen.findByText('找不到这条数据')).toBeInTheDocument()
})
