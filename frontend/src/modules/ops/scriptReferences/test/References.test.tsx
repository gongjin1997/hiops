import { screen, within, act } from '@testing-library/react'
import { expect, it } from 'vitest'
import { msg } from '@/i18n'
import { parsePage } from '../references'
import L from '../messages.json'

import registryMessages from '../../scriptParams/messages.json'
import {
  click,
  cursor,
  script,
  row,
  testScriptDetails,
  fail,
} from '../../scriptDetails/testing/panel'
const hit = { templateId: 't1', templateName: '同名模板', templateVersion: 'v1', kinds: ['step'] }
const response = { scriptId: script.id, items: [hit] }
const { mount, rights, firstPage, search, searchAfterPause, pages } = testScriptDetails({
  path: 'template-references',
  permission: 'deploy.template:read',
  labels: L,
  response,
  firstId: hit.templateId,
  nextItem: { ...hit, templateId: 't2' },
  nextId: 't2',
  previousLabel: hit.templateId,
})
it('旧版本空名称仍按编号分辨，不从同名其他版本取名', () => {
  const old = { ...hit, templateName: '' }
  expect(parsePage({ ...response, items: [old] }, script.id, []).items).toEqual([old])
})

it('已停用脚本仍可看绑定，同编号分版、同名分行，各版只列自己的引用位置', async () => {
  mount(
    () =>
      Response.json({
        ...response,
        items: [
          hit,
          { ...hit, templateVersion: 'v2', kinds: ['step', 'command', 'check'] },
          { ...hit, templateId: 't2', kinds: ['check'] },
        ],
      }),
    rights,
    { status: 'revoked' },
  )
  await click(L.action)
  await screen.findByText('v2')
  const rows = screen.getAllByText(hit.templateName).map((el) => within(el.closest('tr')!))
  expect(rows).toHaveLength(3)
  expect(rows[0].getByText('v1')).toBeTruthy()
  expect(rows[0].queryByText(L.command)).toBeNull()
  expect(rows[1].getByText('t1')).toBeTruthy()
  for (const kind of [L.step, L.command, L.check]) expect(rows[1].getByText(kind)).toBeTruthy()
  expect(rows[2].getByText('t2')).toBeTruthy()
  expect(rows[2].queryByText(L.step)).toBeNull()
  expect(screen.getByText(L.hint)).toBeTruthy()
})

it.each([
  { id: '..' },
  { id: 'bad/id' },
  { id: 's'.repeat(129) },
  { envId: 'other' },
  { envId: undefined },
])('错属或异常编号不提供引用入口 %#', async (patch) => {
  mount(firstPage, rights, patch)
  await screen.findByText('envId' in patch ? registryMessages.missing : row.scriptName)
  expect(screen.queryByText(L.action)).toBeNull()
  expect(pages()).toHaveLength(0)
})

it.each([
  [400, 'scriptId', L.changed],
  [400, 'limit', L.limit],
  [400, 'q', L.query],
  [400, 'cursor', L.cursor],
  [401, '', L.denied],
  [403, '', L.denied],
  [404, '', L.denied],
  [500, '', L.failed],
] as const)('续页 %i %s 隐藏旧行与内部错误', async (status, field, message) => {
  mount((q) => (q.has('cursor') ? fail(status, field) : firstPage()))
  await click(L.action)
  await click(msg.common.nextPage)
  await screen.findByText(message)
  expect(screen.queryByText(hit.templateId)).toBeNull()
  expect(document.body.innerHTML).not.toContain('private-marker')
  if (field === 'cursor') {
    await click(L.restart)
    await screen.findByText(hit.templateId)
    expect(pages().at(-1)?.url.searchParams.has('cursor')).toBe(false)
  }
})

it('查询换回后不接受旧搜索的迟回', async () => {
  let finish!: (res: Response) => void
  const pending = new Promise<Response>((resolve) => {
    finish = resolve
  })
  mount((q) => (q.get('q') === 'old' ? pending : firstPage()))
  await click(L.action)
  await screen.findByText(hit.templateId)
  searchAfterPause('old')
  search('')
  // 清空搜索立即回到第一页，不等下一次防抖。
  expect(pages()).toHaveLength(3)
  await screen.findByText(hit.templateId)
  await act(async () => {
    finish(Response.json({ ...response, items: [{ ...hit, templateName: '迟回' }] }))
    await pending
  })
  expect(screen.queryByText('迟回')).toBeNull()
  expect(screen.getByText(hit.templateId)).toBeTruthy()
})

it.each([
  { scriptId: 'other' },
  { envId: 'other' },
  { items: [hit, hit] },
  { items: Array(21).fill(hit) },
  { items: [{ ...hit, command: 'private-marker' }] },
  { items: [], nextCursor: 'next' },
  { nextCursor: '' },
  { nextCursor: cursor },
])('拒绝错属、重复、额外字段、异常游标 %#', (patch) => {
  expect(() => parsePage({ ...response, ...patch }, script.id, [cursor])).toThrow()
})
it.each([
  { templateId: ' ' },
  { templateVersion: '' },
  { templateVersion: '../v2' },
  { templateVersion: 'v'.repeat(65) },
  { templateName: null },
  { kinds: [] },
  { kinds: ['step', 'step'] },
  { kinds: ['check', 'step'] },
  { kinds: ['other'] },
  { kinds: 'command' },
])('不能推断不完整模板版本或异常引用位置 %#', (patch) => {
  expect(() => parsePage({ ...response, items: [{ ...hit, ...patch }] }, script.id, [])).toThrow(
    L.invalid,
  )
})
