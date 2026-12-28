import { afterEach, expect, it, vi } from 'vitest'
import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import { msg } from '@/i18n'
import { saveCsv } from '@/lib/download'
import { list, refuse } from '@/testing/env'
import { hostOf, online } from '@/testing/hosts'
import { mountAssets, READ } from '../../testing/tree'

vi.mock('@/lib/download', () => ({ saveCsv: vi.fn() }))
afterEach(() => vi.clearAllMocks())

const PERMS = [...READ, 'node.agent:read', 'node.inspect:execute']
const INSPECT = 'POST /nodes/inspect'
const inspectedAt = '2026-10-02T08:00:00Z'
const digest = 'ab'.repeat(32)

type Body = { hostIds: string[]; file?: { path: string; sha256: string } }

/** 答一批：没写的都在线。 */
const answer =
  (special: Record<string, object> = {}) =>
  ({ body }: { body: unknown }) => ({
    inspectedAt,
    items: (body as Body).hostIds.map((hostId) => ({
      hostId,
      status: 'online',
      ...special[hostId],
    })),
  })

const hosts = [online('a'), online('b'), hostOf('c'), hostOf('old', { lifecycleStatus: 'retired' })]

const mount = (reply: unknown, rows = hosts, perms = PERMS) =>
  mountAssets('nodes/inspection', perms, { '/hosts': list(rows), [INSPECT]: reply })

const open = async () => {
  fireEvent.click(await screen.findByRole('button', { name: '开始巡检' }))
  return within(await screen.findByRole('dialog', { name: '开始巡检' }))
}
const submit = (form: Awaited<ReturnType<typeof open>>) =>
  fireEvent.click(form.getByRole('button', { name: '开始巡检' }))
const row = (name: string) => within(screen.getByText(name).closest('tr')!)
const tile = (name: string) => screen.getByRole('button', { name: new RegExp(`^${name}`) })

it('查全部在用的主机，默认只看异常，点统计项换着看', async () => {
  const page = mount(answer({ b: { status: 'offline' }, c: { status: 'none' } }))
  const form = await open()
  await form.findByText('共 3 台，不含已退役的')
  submit(form)
  await screen.findByText('host-b')
  expect(page.writes().map((w) => w.body)).toEqual([{ hostIds: ['a', 'b', 'c'] }])
  expect(screen.queryByText('host-a')).toBeNull()
  expect(row('host-b').getByText('离线')).toBeTruthy()
  expect(row('host-c').getByText('先接入主机')).toBeTruthy()
  expect(screen.getByText('已查完 3 / 3 台')).toBeTruthy()
  // 没有核对文件就没有这一列
  expect(screen.queryByRole('columnheader', { name: '文件' })).toBeNull()
  fireEvent.click(tile('正常'))
  expect(await screen.findByText('host-a')).toBeTruthy()
  expect(screen.queryByText('host-b')).toBeNull()
})

it('核对文件：参数不对不提交，结论和原因写在每一行', async () => {
  const page = mount(
    answer({
      a: { fileStatus: 'mismatch' },
      b: { fileStatus: 'unchecked', reason: '没有读取权限' },
      c: { status: 'none', fileStatus: 'unchecked' },
    }),
  )
  const form = await open()
  await form.findByText('共 3 台，不含已退役的')
  fireEvent.click(form.getByRole('checkbox', { name: '核对文件' }))
  fireEvent.change(await form.findByLabelText('文件路径'), { target: { value: '/etc/../a' } })
  submit(form)
  await form.findByText('请填写文件的绝对路径')
  await form.findByText('请填写 64 位十六进制的 SHA-256 摘要')
  expect(page.writes()).toEqual([])
  fireEvent.change(form.getByLabelText('文件路径'), { target: { value: ' /etc/a.conf ' } })
  fireEvent.change(form.getByLabelText('SHA-256 摘要'), {
    target: { value: `sha256:${digest.toUpperCase()}` },
  })
  submit(form)
  await screen.findByText('不一致')
  const file = { path: '/etc/a.conf', sha256: digest }
  expect(page.writes().at(-1)!.body).toEqual({ hostIds: ['a', 'b', 'c'], file })
  expect(row('host-b').getByText('没有读取权限')).toBeTruthy()
  // 没核对上的不算正常
  expect(tile('正常').textContent).toContain('0')
  expect(tile('文件有差异').textContent).toContain('1')
  page.answer(INSPECT, answer({ a: { fileStatus: 'match' } }))
  fireEvent.click(row('host-a').getByRole('button', { name: '复查' }))
  await waitFor(() => expect(screen.queryByText('host-a')).toBeNull())
  expect(page.writes().at(-1)!.body).toEqual({ hostIds: ['a'], file })
  fireEvent.click(screen.getByRole('button', { name: '导出' }))
  expect(vi.mocked(saveCsv).mock.calls[0][2][0].slice(0, 4)).toEqual([
    'host-a',
    '192.0.2.1',
    '在线',
    '一致',
  ])
})

it('每批 32 台；一批没有读到就停下来，查完的留着，可以单独复查', async () => {
  const many = Array.from({ length: 70 }, (_, i) => online(`h${String(i).padStart(2, '0')}`))
  let calls = 0
  const page = mount((call: { body: unknown }) => {
    if (++calls === 2) return refuse(503, '节点忙')
    return answer({ h01: { status: 'offline' } })(call)
  }, many)
  const form = await open()
  await form.findByText('共 70 台，不含已退役的')
  submit(form)
  await screen.findByText('节点忙')
  expect(page.writes().map((w) => (w.body as Body).hostIds.length)).toEqual([32, 32])
  expect(screen.getByText('已查完 32 / 70 台')).toBeTruthy()
  expect(row('host-h01').getByText('离线')).toBeTruthy()
  expect(row('host-h32').getByText('没有读到')).toBeTruthy()
  fireEvent.click(row('host-h32').getByRole('button', { name: '复查' }))
  await screen.findByText('已查完 33 / 70 台')
  expect(screen.queryByText('节点忙')).toBeNull()
})

it('停止以后不再发后面的批次，迟回的结果不要', async () => {
  let release = (_: unknown) => {}
  const many = Array.from({ length: 40 }, (_, i) => online(`h${i}`))
  const page = mount(() => new Promise((done) => (release = done)), many)
  const form = await open()
  await form.findByText('共 40 台，不含已退役的')
  submit(form)
  fireEvent.click(await screen.findByRole('button', { name: '停止后面的批次' }))
  await screen.findByText(/^已停止/)
  release(answer()({ body: { hostIds: many.slice(0, 32).map((h) => h.id) } }))
  await screen.findByRole('button', { name: '重新巡检' })
  expect(screen.getByText('已查完 0 / 40 台')).toBeTruthy()
  expect(page.writes()).toHaveLength(1)
})

it('没有巡检权限时不给入口', async () => {
  const page = mount(answer(), hosts, [...READ, 'node.agent:read'])
  await screen.findByText(msg.shell.states.forbiddenPageTitle)
  expect(page.reads('/hosts')).toBe(0)
})
