// 基础数据：企业 › 区域 › 安全域一棵树。
import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import { expect, it } from 'vitest'
import type { MasterDataItem } from '@/api/schema'
import { msg } from '@/i18n'
import { mountEnv, refuse } from '@/testing/env'
import { fieldEl } from '@/testing/field'
import { Component } from '../routes'

const M = msg.config.masterData
const node = (
  id: string,
  level: MasterDataItem['level'],
  name: string,
  parentId: string,
  more: Partial<MasterDataItem> = {},
): MasterDataItem => ({
  id,
  level,
  name,
  parentId,
  code: '',
  description: '',
  hostCount: 0,
  ruleCount: 0,
  groupCount: 0,
  updatedAt: '2026-09-01T00:00:00Z',
  updatedBy: 'user:ops',
  ...more,
})
const tree = [
  node('e', 'enterprise', '总公司', '', { hostCount: 3 }),
  node('r', 'region', '华东', 'e', { code: 'EAST', hostCount: 3, ruleCount: 1 }),
  node('z1', 'security_domain', '内网', 'r', { hostCount: 3 }),
  node('z2', 'security_domain', '隔离区', 'r'),
]
const open = (at = 'config/master-data', perms = ['config.item:read', 'config.masterdata:write']) =>
  mountEnv({ page: Component, at, perms, routes: { '/master-data': { items: tree } } })
const row = (name: string) => within(screen.getByText(name).closest('tr')!)
const press = (name: string) => fireEvent.click(screen.getByRole('button', { name }))

it('整棵树默认展开；搜索和筛选留下命中项的各级上级', async () => {
  const page = open()
  await screen.findByText('隔离区')
  expect(row('华东').getByText('EAST')).toBeTruthy()
  fireEvent.change(screen.getByRole('searchbox'), { target: { value: '隔离' } })
  expect(screen.getByText('内网')).toBeTruthy()
  fireEvent.keyDown(screen.getByRole('searchbox'), { key: 'Enter' })
  await waitFor(() => expect(screen.queryByText('内网')).toBeNull())
  for (const name of ['总公司', '华东', '隔离区']) expect(screen.getByText(name)).toBeTruthy()
  expect(page.reads('/master-data')).toBe(1)
})

it('没人用的才能删，用着的写明原因', async () => {
  const page = open()
  await screen.findByText('隔离区')
  const more = async (name: string) => {
    fireEvent.click(row(name).getByRole('button', { name: /更多/ }))
    return screen.findByRole('menuitem', { name: new RegExp('^' + M.delete) })
  }
  const busy = await more('内网')
  expect(busy.getAttribute('aria-disabled')).toBe('true')
  expect(busy.textContent).toContain(M.inUse(0, 3, 0))
  fireEvent.keyDown(busy, { key: 'Escape' })
  await waitFor(() => expect(screen.queryByRole('menuitem')).toBeNull())
  fireEvent.click(await more('隔离区'))
  const dialog = within(await screen.findByRole('dialog'))
  fireEvent.click(dialog.getByRole('button', { name: M.delete }))
  await waitFor(() =>
    expect(page.writes()).toEqual([{ method: 'DELETE', path: '/master-data/z2', body: undefined }]),
  )
})

it('新建下级的层级由上级决定，重名标在名称上', async () => {
  const page = open()
  await screen.findByText('华东')
  fireEvent.click(row('华东').getByRole('button', { name: M.addTitle(M.levels.security_domain) }))
  await screen.findByText(M.childTitle(M.levels.security_domain, '华东'))
  page.answer('POST /master-data', refuse(422, '', { name: '同一上级下已有这个名称' }))
  fireEvent.change(fieldEl('name')!, { target: { value: '内网' } })
  press(msg.common.create)
  await screen.findByText('同一上级下已有这个名称')
  page.answer('POST /master-data', tree[3])
  fireEvent.change(fieldEl('name')!, { target: { value: '办公网' } })
  press(msg.common.create)
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(page.writes().at(-1)?.body).toEqual({ name: '办公网', parentId: 'r' })
})

it('编辑只改名称、编码和说明', async () => {
  const page = open()
  await screen.findByText('华东')
  fireEvent.click(row('华东').getByRole('button', { name: M.edit }))
  await screen.findByText(M.editTitle('华东'))
  fireEvent.change(fieldEl('code')!, { target: { value: '' } })
  press(msg.common.save)
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(page.writes()).toEqual([
    { method: 'PUT', path: '/master-data/r', body: { name: '华东', code: '', description: '' } },
  ])
})

it('只能查看的人没有写入口', async () => {
  open('config/master-data', ['config.item:read'])
  await screen.findByText('华东')
  expect(screen.queryByRole('button', { name: M.create })).toBeNull()
  expect(screen.queryByRole('columnheader', { name: M.cols.actions })).toBeNull()
})
