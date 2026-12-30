import { screen, within } from '@testing-library/react'
import { expect, it } from 'vitest'
import { parsePage } from '../records'
import L from '../messages.json'

import registryMessages from '../../scriptParams/messages.json'
import { click, cursor, script, row, testScriptDetails } from '../../scriptDetails/testing/panel'
const hit = {
  nodeId: 'n1',
  nodeName: '同名节点',
  state: 'included',
  syncedRevision: 7,
  syncedAt: '2026-10-02T03:04:05Z',
}
const response = {
  scriptId: script.id,
  sha256: script.sha256,
  revision: script.revision,
  items: [hit],
}
const { mount, rights, firstPage, pages } = testScriptDetails({
  path: 'node-status',
  permission: 'node.agent:read',
  labels: L,
  response,
  firstId: hit.nodeId,
  nextItem: { ...hit, nodeId: 'n2' },
  nextId: 'n2',
  previousLabel: L.included,
})
it('同名异编号各自展示四态，缺回执不借用其他行', async () => {
  mount(() =>
    Response.json({
      ...response,
      items: [
        hit,
        { ...hit, nodeId: 'n2', state: 'missing' },
        { ...hit, nodeId: 'n3', state: 'stale' },
        { nodeId: 'n4', nodeName: hit.nodeName, state: 'unknown' },
      ],
    }),
  )
  await click(L.action)
  await screen.findByText('n4')
  for (const [i, state] of [L.included, L.missing, L.stale, L.unknown].entries()) {
    const tr = screen.getByText('n' + (i + 1)).closest('tr')!
    expect(within(tr).getByText(state)).toBeTruthy()
  }
})

it.each([
  { status: 'revoked' },
  { digestMismatch: true },
  { revision: undefined },
  { sha256: 'wrong' },
  { envId: 'other' },
  { approvedSha256: 'b'.repeat(64) },
])('异常登记没有入口 %#', async (patch) => {
  mount(firstPage, rights, patch)
  await screen.findByText('envId' in patch ? registryMessages.missing : row.scriptName)
  expect(screen.queryByText(L.action)).toBeNull()
  expect(pages()).toHaveLength(0)
})

it.each([
  { scriptId: 'other' },
  { revision: 6 },
  { sha256: 'b'.repeat(64) },
  { envId: 'other' },
  { items: [hit, hit] },
  { items: [{ ...hit, address: 'hidden' }] },
  { nextCursor: cursor },
])('拒绝错属、重复、额外字段或游标循环 %#', (patch) => {
  expect(() => parsePage({ ...response, ...patch }, script, [cursor])).toThrow()
})
it.each([
  { syncedAt: undefined },
  { syncedAt: 'invalid' },
  { syncedAt: '2026-02-29T03:04:05Z' },
  { syncedAt: '2026-01-01T24:00:00Z' },
  { syncedRevision: null },
  { syncedRevision: 0 },
  { syncedRevision: 7.1 },
  { state: 'other' },
])('不能将无效回执列为已确认 %#', (patch) => {
  const item = parsePage({ ...response, items: [{ ...hit, ...patch }] }, script, []).items[0]
  expect(item).toEqual({ nodeId: hit.nodeId, nodeName: hit.nodeName, state: 'unknown' })
})
it('较高登记包修订可用，低修订或早于脚本登记的回执按过期处理', () => {
  const read = (n: number, approvedAt?: string) =>
    parsePage(
      { ...response, items: [{ ...hit, syncedRevision: n }] },
      { ...script, approvedAt },
      [],
    ).items[0].state
  expect(read(8)).toBe('included')
  expect(read(6)).toBe('stale')
  expect(read(8, '2026-10-03T01:00:00Z')).toBe('stale')
})
