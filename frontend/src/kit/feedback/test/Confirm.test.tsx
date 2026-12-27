// 确认框键盘与焦点回归（DESIGN.md「弹出层」「危险操作与生产确认」）：
// 1. 普通确认框打开后默认焦点落在“取消”，避免误回车触发危险操作；
// 2. 输入名称确认打开后焦点落在确认输入框，输入完全一致前危险按钮保持禁用，回车不提交。
import { afterEach, describe, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, renderHook, screen, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { ConfirmProvider, useConfirm } from '@/kit'

afterEach(cleanup)

function Wrapper({ children }: { children: ReactNode }) {
  return (
    <>
      <ConfirmProvider>{children}</ConfirmProvider>
    </>
  )
}

describe('ConfirmProvider 焦点，普通确认、输入名称确认的门禁（DESIGN.md「弹出层」）', () => {
  it('普通确认框默认聚焦“取消”，点取消返回 false', async () => {
    const { result } = renderHook(useConfirm, { wrapper: Wrapper })
    let resolved: boolean | undefined
    act(() => {
      void result
        .current({
          title: '移除成员“王敏”？',
          content: '移除后她将无法访问这个环境。',
          okText: '移除',
          danger: true,
        })
        .then((v) => {
          resolved = v
        })
    })

    const cancel = await screen.findByRole('button', { name: '取消' })
    await waitFor(() => expect(document.activeElement).toBe(cancel))
    fireEvent.click(cancel)
    await waitFor(() => expect(resolved).toBe(false))
  })

  it('输入名称确认聚焦输入框，完全一致前危险按钮禁用，匹配后提交并返回 true', async () => {
    const onOk = vi.fn().mockResolvedValue(undefined)
    const { result } = renderHook(useConfirm, { wrapper: Wrapper })
    let resolved: boolean | undefined
    act(() => {
      void result
        .current({
          title: '删除环境“华东生产”',
          content: '删除后配置和历史记录不可恢复。',
          okText: '确认删除',
          danger: true,
          productionLabel: '生产 · 华东生产',
          typeKind: 'environment',
          typeToConfirm: '华东生产',
          onOk,
        })
        .then((v) => {
          resolved = v
        })
    })

    const input = await screen.findByRole('textbox')
    await waitFor(() => expect(document.activeElement).toBe(input))
    const okBtn = screen.getByRole('button', { name: '确认删除' }) as HTMLButtonElement
    expect(okBtn.disabled).toBe(true)
    expect(screen.getByText('生产 · 华东生产')).toBeTruthy()

    fireEvent.change(input, { target: { value: '华东' } })
    fireEvent.keyDown(input, { key: 'Enter', keyCode: 13 })
    expect(okBtn.disabled).toBe(true)
    expect(onOk).not.toHaveBeenCalled()

    fireEvent.change(input, { target: { value: '华东生产' } })
    expect(okBtn.disabled).toBe(false)
    fireEvent.click(okBtn)
    await waitFor(() => expect(resolved).toBe(true))
    expect(onOk).toHaveBeenCalledOnce()
  })
})

it('批量范围变化会撤下未提交的确认，失效后再打开直接取消', async () => {
  const { result } = renderHook(useConfirm, { wrapper: Wrapper })
  const controller = new AbortController()
  const onOk = vi.fn()
  const options = {
    title: '删除选中的三条规则？',
    okText: '确认删除',
    signal: controller.signal,
    onOk,
  }
  let choice!: Promise<boolean>
  act(() => {
    choice = result.current(options)
  })
  await screen.findByRole('button', { name: options.okText })
  act(() => controller.abort())
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  await expect(choice).resolves.toBe(false)
  await expect(result.current(options)).resolves.toBe(false)
  expect(onOk).not.toHaveBeenCalled()
})

it.each(['success', 'failure'])('失效确认的迟回结果 %s 不覆盖新一轮确认', async (status) => {
  const { result } = renderHook(useConfirm, { wrapper: Wrapper })
  const controller = new AbortController()
  let finish!: () => void
  const onOk = vi.fn(
    () =>
      new Promise<void>((resolve, reject) => {
        finish = () => (status === 'success' ? resolve() : reject(new Error('先前的操作失败')))
      }),
  )
  let old!: Promise<boolean>
  act(() => {
    old = result.current({ title: '第一轮', okText: '提交第一轮', signal: controller.signal, onOk })
  })
  fireEvent.click(await screen.findByRole('button', { name: '提交第一轮' }))
  expect(onOk).toHaveBeenCalledOnce()
  act(() => controller.abort())
  let latest!: Promise<boolean>
  act(() => {
    latest = result.current({ title: '第二轮', okText: '提交第二轮' })
  })
  await act(async () => finish())
  expect(screen.queryByText('先前的操作失败')).toBeNull()
  fireEvent.click(await screen.findByRole('button', { name: '提交第二轮' }))
  await expect(latest).resolves.toBe(true)
  await expect(old).resolves.toBe(false)
})
