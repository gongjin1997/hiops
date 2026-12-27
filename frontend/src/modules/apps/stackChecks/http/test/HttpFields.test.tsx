import { useState } from 'react'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'

import { TestShell } from '@/testing/shell'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { msg } from '@/i18n'
import { CheckRow } from '../../CheckRow'
import { checked, type Draft } from '../../model'
import M from '../../messages.json'
import L from '../messages.json'
import { ConfirmProvider } from '@/kit'

const addr = 'https://fixture.invalid/check'
function mount(extra: Record<string, unknown> = {}, locked = false) {
  let row: Draft = {
    name: 'http',
    checkType: 'http',
    config: { url: addr, ...extra },
    timeoutSeconds: 40,
  }
  const network = vi.fn()
  vi.stubGlobal('fetch', network)
  function Page({ disabled }: { disabled: boolean }) {
    const [current, setCurrent] = useState(row)
    return (
      <CheckRow
        index={0}
        row={current}
        rows={[current]}
        locked={disabled}
        remove={() => undefined}
        change={(next) => {
          row = next
          setCurrent(next)
        }}
      />
    )
  }
  const page = (disabled: boolean) => (
    <TestShell>
      <ConfirmProvider>
        <Page disabled={disabled} />
      </ConfirmProvider>
    </TestShell>
  )
  const { rerender } = render(page(locked))
  return {
    current: () => row.config,
    valid: () => !!checked([row]),
    lock: () => rerender(page(true)),
    network,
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
const click = async (name: string) => fireEvent.click(await screen.findByRole('button', { name }))
const change = (name: string, value: string) =>
  fireEvent.change(screen.getByLabelText(name), { target: { value } })
const method = async (label: string) => {
  fireEvent.mouseDown(screen.getByRole('combobox', { name: L.method }))
  fireEvent.click(await screen.findByText(label, { selector: "[role='option'] *" }))
}
it('方法、判据与扩展字段互不覆盖，清除两端回到服务端默认', async () => {
  const { current, valid, network } = mount({ other: 'extension' })
  await method('POST')
  change(L.min, '204')
  change(L.max, '299')
  change(L.body, ' exact \n')
  change(M.address, addr + '/test')
  expect(current()).toEqual({
    url: addr + '/test',
    method: 'POST',
    other: 'extension',
    expectStatusMin: 204,
    expectStatusMax: 299,
    expectBodyContains: ' exact \n',
  })
  change(L.min, '')
  expect(valid()).toBe(false)
  await screen.findByText(L.onlyMax)
  change(L.max, '')
  expect(valid()).toBe(true)
  expect(current()).not.toHaveProperty('expectStatusMax')
  expect(network).not.toHaveBeenCalled()
})
it('切到 HEAD 须确认清除正文，取消完整保留', async () => {
  const { current, valid } = mount({ method: 'GET', expectBodyContains: ' keep ' })
  await method('HEAD')
  await click(msg.common.cancel)
  expect(current().method).toBe('GET')
  expect(current().expectBodyContains).toBe(' keep ')
  await method('HEAD')
  await click(L.confirmHead)
  await screen.findByText(L.head)
  expect(current()).toEqual({ url: addr, method: 'HEAD' })
  expect(valid()).toBe(true)
  expect(screen.queryByLabelText(L.body)).toBeNull()
})
it('旧 HEAD 带正文不自动删除，明确移除后可保存', async () => {
  const { current, valid } = mount({ method: 'HEAD', expectBodyContains: 'keep' })
  await screen.findByText(L.conflict)
  expect(valid()).toBe(false)
  await click(L.clear)
  expect(valid()).toBe(true)
  expect(current()).not.toHaveProperty('expectBodyContains')
})
it('旧头取消保留，重复键拒绝，改名后只写一份映射', async () => {
  const { current } = mount({ headers: { 'X-Mode': 'a' } })
  await click(L.edit)
  change(L.value + ' 1', 'b')
  await click(msg.common.cancel)
  await click(msg.common.continueEditing)
  expect(screen.getByDisplayValue('b')).toBeTruthy()
  await click(msg.common.cancel)
  await click(msg.common.leave)
  expect(current().headers).toEqual({ 'X-Mode': 'a' })
  await click(L.edit)
  await click(L.add)
  change(L.name + ' 2', 'x-mode')
  await click(L.apply)
  await screen.findByText(L.duplicate)
  expect(current().headers).toEqual({ 'X-Mode': 'a' })
  change(L.name + ' 2', 'X-Other')
  change(L.value + ' 2', ' 0 ')
  await click(L.apply)
  expect(current().headers).toEqual({ 'X-Mode': 'a', 'X-Other': ' 0 ' })
})
it('移除所有头不清除其他字段', async () => {
  const { current } = mount({ headers: { k: 'v' }, expectStatusMin: 202 })
  await click(L.edit)
  await click(L.remove + ' 1')
  await click(L.apply)
  expect(current()).toEqual({ url: addr, headers: {}, expectStatusMin: 202 })
})
it('撤权后取消未提交的头修改', async () => {
  const { current, lock } = mount()
  await click(L.edit)
  await click(L.add)
  change(L.name + ' 1', 'X-Trace')
  lock()
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(current()).toEqual({ url: addr })
})
it('撤权迟回确认不能清空原正文', async () => {
  const { current, lock } = mount({ expectBodyContains: 'hold' })
  await method('HEAD')
  await screen.findByText(L.removeBody)
  lock()
  await click(L.confirmHead)
  await waitFor(() => expect(current()).toEqual({ url: addr, expectBodyContains: 'hold' }))
})
it('不回显受保护旧值，不产生操作', async () => {
  const marker = crypto.randomUUID()
  const { valid, network } = mount({ headers: { Authorization: marker } })
  await screen.findByText(L.blocked)
  expect(!document.body.innerHTML.includes(marker) && !valid()).toBe(true)
  expect(screen.queryByText(L.edit)).toBeNull()
  expect(network).not.toHaveBeenCalled()
})
it('敏感地址与头粘贴不写回也不进入提示', async () => {
  const { current } = mount()
  const marker = crypto.randomUUID()
  change(M.address, addr + '?token=' + marker)
  await screen.findByText(L.sensitive)
  expect(!document.body.innerHTML.includes(marker) && current().url === addr).toBe(true)
  await click(L.edit)
  await click(L.add)
  change(L.name + ' 1', 'X-Mode')
  change(L.value + ' 1', 'Bearer ' + marker)
  await click(L.apply)
  await within(screen.getByRole('dialog')).findByText(L.sensitive)
  expect(!document.body.innerHTML.includes(marker) && !current().headers).toBe(true)
})
it('只读没有编辑头入口', () => {
  mount({ headers: { 'X-Mode': 'a' } }, true)
  expect(screen.queryByText(L.edit)).toBeNull()
  expect(screen.getByLabelText<HTMLInputElement>(M.address).disabled).toBe(true)
})
