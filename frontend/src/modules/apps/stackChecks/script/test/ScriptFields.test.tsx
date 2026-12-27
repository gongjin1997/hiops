import { useState } from 'react'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'

import { TestShell } from '@/testing/shell'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { msg } from '@/i18n'
import { CheckRow } from '../../CheckRow'
import { checked, type Draft } from '../../model'
import { scriptSession, type Access } from '../access'
import L from '../messages.json'
import { ConfirmProvider } from '@/kit'

const first = {
  appId: 'a',
  id: 's',
  scriptName: 'demo',
  status: 'approved',
  sha256: 'a'.repeat(64),
  type: 'shell',
  executeUser: 'svc',
  paramRules: { hostName: '.*', zone: '.*' },
}
const other = {
  ...first,
  id: 'py',
  type: 'python3',
  scriptName: 'another',
  sha256: 'b'.repeat(64),
  paramRules: {},
}
const prior = {
  scriptId: 's',
  executeUser: 'svc',
  scriptArgs: { hostName: ' 0 ', zone: 'x' },
  extra: 'extension',
}
const result = () => Response.json({ items: [first, other] })
const click = async (name: string) => fireEvent.click(await screen.findByRole('button', { name }))
const change = (name: string, value: string) =>
  fireEvent.change(screen.getByLabelText(name), { target: { value } })
const choose = async (value: string) => {
  fireEvent.mouseDown(screen.getByRole('combobox', { name: L.select }))
  fireEvent.click(await screen.findByText(value, { selector: "[role='option'] *" }))
}
function mount(
  config: Draft['config'] = prior,
  fetcher: () => Promise<Response> = async () => result(),
  locked = false,
) {
  const source: Draft = { name: 'test', checkType: 'script', config, timeoutSeconds: 120 }
  const network = vi.fn(fetcher)
  vi.stubGlobal('fetch', network)
  let row = source
  const session = {}
  const current = { env: 'main', app: 'a', session, valid: () => true }
  function Page({ access, disabled }: { access?: Access; disabled: boolean }) {
    const [draft, setDraft] = useState(source)
    return (
      <CheckRow
        index={0}
        row={draft}
        rows={[draft]}
        access={access}
        locked={disabled}
        remove={() => undefined}
        change={(value) => {
          row = value
          setDraft(value)
        }}
      />
    )
  }
  const page = (access?: Access, disabled = false) => (
    <TestShell>
      <ConfirmProvider>
        <Page access={access} disabled={disabled} />
      </ConfirmProvider>
    </TestShell>
  )
  const { rerender } = render(page(current, locked))
  return {
    row: () => row,
    valid: () => checked([row], session),
    network,
    revoke: () => rerender(page()),
    swap: () => rerender(page({ ...current, session: {} })),
    restore: () => rerender(page(current)),
  }
}
beforeEach(() => {
  const style = window.getComputedStyle.bind(window)
  vi.spyOn(window, 'getComputedStyle').mockImplementation((el) => style(el))
})
afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

it('仅显式打开读取列表，应用保留原参数空白、扩展及账号', async () => {
  const { row, valid, network } = mount()
  expect(network).not.toHaveBeenCalled()
  await click(L.title)
  await screen.findByLabelText(L.exit)
  expect(network).toHaveBeenCalledTimes(1)
  expect(network).toHaveBeenCalledWith(
    '/api/v1/environments/main/ops/scripts',
    expect.objectContaining({ method: 'GET' }),
  )
  change(L.arg + ' zone', '  new  ')
  change(L.exit, '255')
  await click(L.apply)
  expect(row().config).toEqual({
    ...prior,
    scriptArgs: { hostName: ' 0 ', zone: '  new  ' },
    expectExitCode: 255,
  })
  expect(valid()![0].timeoutSeconds).toBe(120)
  expect(Reflect.ownKeys(valid()![0])).not.toContain(scriptSession)
})
it('改绑历史名称需二次确认，取消保留原定位和参数', async () => {
  const cfg = { scriptName: 'demo', scriptArgs: { old: 'keep' }, targetHosts: ['example'] }
  const { row } = mount(cfg)
  await click(L.title)
  await screen.findByRole('combobox', { name: L.select })
  await choose('another · py')
  await click(L.apply)
  await screen.findByText(L.replace)
  const confirm = screen.getAllByRole('dialog').find((el) => el.textContent?.includes(L.replace))!
  fireEvent.click(within(confirm).getByText(msg.common.cancel))
  expect(row().config).toEqual(cfg)
  await click(L.apply)
  await click(L.ok)
  await waitFor(() =>
    expect(row().config).toEqual({
      scriptId: 'py',
      executeUser: 'svc',
      scriptArgs: {},
      expectExitCode: 0,
      targetHosts: ['example'],
    }),
  )
})
it('声明必须逐项赋值，允许显式空文本', async () => {
  const { row, valid } = mount({})
  expect(valid()).toBeUndefined()
  await click(L.title)
  await screen.findByRole('combobox', { name: L.select })
  await choose('demo · s')
  await screen.findByText(L.missing)
  change(L.arg + ' zone', '0')
  expect(screen.queryByText(L.apply)).toBeNull()
  await click(L.blank + ' hostName')
  await click(L.apply)
  expect(row().config.scriptArgs).toEqual({ hostName: '', zone: '0' })
})
it('粘贴凭据不进入控件或草稿', async () => {
  const { row } = mount()
  await click(L.title)
  await screen.findByLabelText(L.exit)
  const marker = crypto.randomUUID()
  change(L.arg + ' zone', 'Bearer ' + marker)
  await screen.findByText(L.sensitive)
  expect(!document.body.innerHTML.includes(marker) && !screen.queryByText(L.apply)).toBe(true)
  await click(msg.common.cancel)
  expect(row().config).toEqual(prior)
})
it.each(['-1', '256', '1.5', ''])('非法退出码 %# 不自动改写或应用', async (value) => {
  const { row } = mount()
  await click(L.title)
  await screen.findByLabelText(L.exit)
  change(L.exit, value)
  await screen.findByText(L.exitError)
  expect(screen.queryByText(L.apply)).toBeNull()
  expect(row().config).toEqual(prior)
})
it('脚本检查的退出码还没通过校验时也可继续编辑或明确放弃', async () => {
  const { row } = mount()
  await click(L.title)
  await screen.findByLabelText(L.exit)
  change(L.exit, '1000')
  await screen.findByText(L.exitError)
  await click(msg.common.cancel)
  await click(msg.common.continueEditing)
  expect(screen.getByDisplayValue('1000')).toBeTruthy()
  await click(msg.common.cancel)
  await click(msg.common.leave)
  await waitFor(() => expect(screen.queryByLabelText(L.exit)).toBeNull())
  expect(row().config).toEqual(prior)
})

it('旧声明不符不回显参数', async () => {
  const marker = crypto.randomUUID()
  const { row } = mount({ ...prior, scriptArgs: { other: marker } })
  await click(L.title)
  await screen.findByText(L.unavailable)
  expect(!document.body.innerHTML.includes(marker) && !screen.queryByText(L.apply)).toBe(true)
  await click(msg.common.cancel)
  expect((row().config.scriptArgs as Record<string, string>).other === marker).toBe(true)
})
it('无权限和只读不读取', () => {
  const { network, revoke } = mount(prior, async () => result(), true)
  expect(screen.queryByText(L.title)).toBeNull()
  revoke()
  expect(screen.queryByText(L.title)).toBeNull()
  expect(network).not.toHaveBeenCalled()
})
it.each([403, 404, 500])('列表失败 %i 保留旧值且无详情调用', async (status) => {
  const { network, row } = mount(prior, async () =>
    Response.json({ error: { message: 'failed' } }, { status }),
  )
  await click(L.title)
  await screen.findByText(L.failed)
  expect(network).toHaveBeenCalledTimes(1)
  expect(row().config).toEqual(prior)
})
it.each(['revoke', 'swap', 'close'])('迟回列表在 %s 后不再可用', async (mode) => {
  let done!: (r: Response) => void
  const { row, revoke, swap } = mount(
    prior,
    () =>
      new Promise((resolve) => {
        done = resolve
      }),
  )
  await click(L.title)
  await screen.findByRole('dialog')
  if (mode === 'revoke') revoke()
  else if (mode === 'swap') swap()
  else await click(msg.common.close)
  await act(async () => done(result()))
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(screen.queryByText(L.apply)).toBeNull()
  expect(row().config).toEqual(prior)
})
it('撤权时放弃未完成的确认，重新授权不回显旧弹窗', async () => {
  const { row, revoke, swap } = mount()
  await click(L.title)
  await screen.findByLabelText(L.exit)
  await choose('another · py')
  await click(L.apply)
  await screen.findByText(L.replace)
  revoke()
  swap()
  await click(L.ok)
  expect(row().config).toEqual(prior)
  expect(screen.queryByRole('dialog')).toBeNull()
})
it('更换主体停用刚配置的检查，必须再确认', async () => {
  const { row, swap } = mount()
  await click(L.title)
  await screen.findByLabelText(L.exit)
  change(L.exit, '2')
  await click(L.apply)
  swap()
  await screen.findByText(L.stale)
  expect(checked([row()], {})).toBeUndefined()
})
it('脚本检查全部提示使用准确登记语义，不含批准旧称，且仍排除撤销/摘要异常并保留按登记编号重验说明', async () => {
  const allCopy = Object.values(L).join('\n')
  expect(allCopy).not.toMatch(/批准|审批/)
  expect(L.need).toBe('请选择已登记且可用的脚本。')
  expect(L.skipped).toContain('未登记或已撤销')
  expect(L.policy).toContain('按登记编号重新校验')

  const revoked = { ...first, id: 'revoked-1', scriptName: 'revoked-script', status: 'revoked' }
  const mismatched = { ...first, id: 'mismatch-1', scriptName: 'bad-digest', digestMismatch: true }
  mount({}, async () => Response.json({ items: [first, revoked, mismatched] }))
  expect(screen.getByText(L.need)).toBeTruthy()
  expect(document.body.textContent).not.toMatch(/批准|审批/)

  await click(L.title)
  await screen.findByRole('combobox', { name: L.select })
  expect(screen.getByText(L.skipped)).toBeTruthy()
  await choose('demo · s')
  expect(screen.getByText(L.policy)).toBeTruthy()
  expect(screen.getByText('svc')).toBeTruthy()
  expect(document.body.textContent).not.toContain('revoked-script')
  expect(document.body.textContent).not.toContain('bad-digest')
  expect(document.body.textContent).not.toMatch(/批准|审批/)
})
