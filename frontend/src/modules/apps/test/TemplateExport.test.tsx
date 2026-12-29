// 模板导出：单个按选定版本下载，多个打成一个 ZIP。文件内容原样来自服务端。
import { act, fireEvent, screen, waitFor, within } from '@testing-library/react'
import { unzipSync } from 'fflate'
import { beforeEach, expect, it, vi } from 'vitest'

import { msg } from '@/i18n'
import { mountEnv, refuse, type Call } from '@/testing/env'
import { entryName } from '../batchExport/templateArchive'
import B from '../batchExport/batchExportMessages.json'
import M from '../templateExport/templateExportMessages.json'
import { Component } from '../routes'

const T = msg.apps.templates
const row = (id: string, version = 'v2') => ({
  id,
  name: '示例模板',
  version,
  revision: id + '-' + version,
  stepCount: 0,
  parameterCount: 0,
  runnable: false,
  updatedAt: '2026-12-01T00:00:00Z',
})
const items = [row('a'), row('b+'), row('c')]
const versions = {
  templateId: 'a',
  currentVersion: 'v2',
  revision: 'a-v2',
  items: [
    { ...row('a', 'v1'), current: false },
    { ...row('a'), current: true },
  ],
}
// 带长整数、空格和末尾换行，看文件有没有被重新序列化
const raw = (id: string) =>
  `{"formatVersion":1, "template":{"name":"${id}","steps":[{"n":9007199254740993}]}}\n`
const file = (call: Call) => new Response(raw(decodeURIComponent(call.path.split('/')[3])))

let saved: { name: string; blob: Blob }[] = []
beforeEach(() => {
  saved = []
  let blob: Blob
  vi.spyOn(URL, 'createObjectURL').mockImplementation((value) => {
    blob = value as Blob
    return 'blob:local'
  })
  vi.spyOn(URL, 'revokeObjectURL').mockImplementation(() => {})
  vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(function (
    this: HTMLAnchorElement,
  ) {
    saved.push({ name: this.download, blob })
  })
})
const mount = (exported: unknown = file) =>
  mountEnv({
    page: Component,
    at: 'apps/templates',
    perms: ['deploy.template:read'],
    routes: {
      '/deploy/templates': { items, total: items.length },
      '/deploy/templates/a/versions': versions,
      '/deploy/templates/*/export': exported,
    },
  })
const bytes = (blob: Blob) =>
  new Promise<Uint8Array>((resolve, reject) => {
    const reader = new FileReader()
    reader.onload = () => resolve(new Uint8Array(reader.result as ArrayBuffer))
    reader.onerror = () => reject(reader.error)
    reader.readAsArrayBuffer(blob)
  })
const text = (data: Uint8Array) => new TextDecoder().decode(data)
const rows = () => screen.findAllByRole('row', { name: /示例模板/ })
const sent = (calls: Call[]) =>
  calls
    .filter((c) => c.path.endsWith('/export'))
    .map((c) => [c.path, Object.fromEntries(c.query)] as const)

it('导出所选版本，带上那个版本的修订，文件内容一个字节不改', async () => {
  const { calls } = mount()
  fireEvent.click(within((await rows())[0]).getByRole('button', { name: T.export }))
  const dialog = within(await screen.findByRole('dialog', { name: M.title }))
  fireEvent.mouseDown(await dialog.findByRole('combobox'))
  fireEvent.click(await screen.findByTitle('v1'))
  expect(sent(calls)).toEqual([])
  fireEvent.click(dialog.getByRole('button', { name: T.export }))
  await waitFor(() => expect(saved).toHaveLength(1))
  expect(saved[0].name).toBe('示例模板-v1.json')
  expect(text(await bytes(saved[0].blob))).toBe(raw('a'))
  expect(sent(calls)).toEqual([['/deploy/templates/a/export', { version: 'v1', revision: 'a-v1' }]])
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
})

it('导出失败时原因留在对话框里，不生成文件', async () => {
  mount(refuse(404, '找不到这个模板版本'))
  fireEvent.click(within((await rows())[0]).getByRole('button', { name: T.export }))
  const dialog = within(await screen.findByRole('dialog', { name: M.title }))
  const ok = dialog.getByRole<HTMLButtonElement>('button', { name: T.export })
  await waitFor(() => expect(ok.disabled).toBe(false))
  fireEvent.click(ok)
  await dialog.findByText(/找不到这个模板版本/)
  expect(saved).toEqual([])
})

const openBatch = async (count: number) => {
  for (const item of (await rows()).slice(0, count))
    fireEvent.click(within(item).getByRole('checkbox'))
  fireEvent.click(screen.getByRole('button', { name: B.batch }))
  return within(await screen.findByRole('dialog'))
}

it('批量导出至少选两个；连点只下载一次，ZIP 里每个模板一个文件', async () => {
  const { calls } = mount()
  fireEvent.click(within((await rows())[0]).getByRole('checkbox'))
  expect(screen.getByRole<HTMLButtonElement>('button', { name: B.batch }).disabled).toBe(true)
  fireEvent.click(within((await rows())[0]).getByRole('checkbox'))
  const ok = (await openBatch(2)).getByRole('button', { name: B.confirm })
  act(() => {
    ok.click()
    ok.click()
  })
  await waitFor(() => expect(saved).toHaveLength(1))
  expect(sent(calls)).toEqual([
    ['/deploy/templates/a/export', { version: 'v2', revision: 'a-v2' }],
    ['/deploy/templates/b%2B/export', { version: 'v2', revision: 'b+-v2' }],
  ])
  const entries = unzipSync(await bytes(saved[0].blob))
  expect(Object.entries(entries).map(([name, data]) => [name, text(data)])).toEqual([
    ['001-示例模板-v2.json', raw('a')],
    ['002-示例模板-v2.json', raw('b+')],
  ])
})

it('有一个已被改过时跳过它，其余照常打包并写明少了几个', async () => {
  mount((call: Call) => (call.path.includes('b%2B') ? refuse(404) : file(call)))
  const dialog = await openBatch(3)
  fireEvent.click(dialog.getByRole('button', { name: B.confirm }))
  await dialog.findByText(B.stale)
  await waitFor(() => expect(saved).toHaveLength(1))
  expect(Object.keys(unzipSync(await bytes(saved[0].blob)))).toEqual([
    '001-示例模板-v2.json',
    '003-示例模板-v2.json',
  ])
})

it('读到一半没有权限时停下，不生成文件', async () => {
  const { calls } = mount((call: Call) => (call.path.includes('b%2B') ? refuse(403) : file(call)))
  const dialog = await openBatch(3)
  fireEvent.click(dialog.getByRole('button', { name: B.confirm }))
  await dialog.findByText(B.denied)
  expect(sent(calls)).toHaveLength(2)
  expect(saved).toEqual([])
})

it('取消后迟到的文件不下载，也不再读下一个', async () => {
  let finish!: (value: Response) => void
  const wait = new Promise<Response>((resolve) => {
    finish = resolve
  })
  const { calls } = mount(() => wait)
  const dialog = await openBatch(3)
  fireEvent.click(dialog.getByRole('button', { name: B.confirm }))
  await waitFor(() => expect(sent(calls)).toHaveLength(1))
  fireEvent.click(dialog.getByRole('button', { name: msg.common.cancel }))
  await act(async () => {
    finish(new Response(raw('a')))
    await wait
  })
  expect(sent(calls)).toHaveLength(1)
  expect(saved).toEqual([])
})

it('ZIP 里的文件名不含目录、设备名和危险字符，长名和重名也不冲突', () => {
  const names = ['../CON', 'a\\..\\b', '文件名'.repeat(90), 'a/b', 'a:b', '\u202E', '.', ''].map(
    (name, i) => entryName({ ...items[0], name }, i),
  )
  expect(new Set(names).size).toBe(names.length)
  for (const name of names) {
    expect(name).toMatch(/^\d{3}-[\p{L}\p{N}_-]+-v2\.json$/u)
    expect(new TextEncoder().encode(name).length).toBeLessThan(255)
  }
})
