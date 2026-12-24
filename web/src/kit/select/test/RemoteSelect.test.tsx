// RemoteSelect 底座单测（DESIGN.md「输入与选择」「改底座的规则」、DEF-FE-01）：默认适应列宽、最大宽度不溢出容器、点击与键盘选择及清除。
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { msg } from '@/i18n'
import { RemoteSelect } from '@/kit'
import { useState, type ReactNode } from 'react'

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
})

function wrap(ui: ReactNode) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <>
      <QueryClientProvider client={client}>{ui}</QueryClientProvider>
    </>,
  )
}

describe('RemoteSelect 底座列宽自适应与交互', () => {
  it('默认按 100% 占满所在列，显式像素宽度亦受 maxWidth: 100% 约束', () => {
    const fetchPage = vi.fn(async () => ({ items: [] }))
    const { container } = wrap(
      <>
        <RemoteSelect aria-label="默认列宽" queryKey={['rs-default']} fetchPage={fetchPage} />
        <RemoteSelect
          aria-label="指定宽度"
          width={480}
          queryKey={['rs-fixed']}
          fetchPage={fetchPage}
        />
      </>,
    )
    const selects = container.querySelectorAll<HTMLElement>('[data-select]')
    expect(selects).toHaveLength(2)
    expect(selects[0]!.style.width).toBe('100%')
    expect(selects[0]!.style.maxWidth).toBe('100%')
    expect(selects[1]!.style.width).toBe('480px')
    expect(selects[1]!.style.maxWidth).toBe('100%')
  })

  it('支持点击与键盘方向键/回车/PageDown 选择、清除，且不自动高亮首项', async () => {
    const fetchPage = vi.fn(async (_q: string, cursor: string) => {
      if (cursor === 'p2') return { items: [{ id: 'c3', name: '候选三' }] }
      return {
        items: [
          { id: 'c1', name: '候选一' },
          { id: 'c2', name: '候选二' },
        ],
        nextCursor: 'p2',
      }
    })
    const picked: (string | undefined)[] = []
    function Demo() {
      const [val, setVal] = useState<string | undefined>()
      return (
        <RemoteSelect
          aria-label="远程对象"
          queryKey={['rs-kbd']}
          fetchPage={fetchPage}
          value={val}
          onChange={(v) => {
            picked.push(v)
            setVal(v)
          }}
        />
      )
    }
    wrap(<Demo />)
    const input = screen.getByRole('combobox', { name: '远程对象' })

    // 打开下拉并按 PageDown 加载下一页，再用键盘选中第一项
    fireEvent.mouseDown(input)
    await screen.findByText('候选一')
    fireEvent.keyDown(input, { key: 'PageDown' })
    await screen.findByText('候选三')
    expect(fetchPage).toHaveBeenCalledTimes(2)

    // 不自动高亮第一项：打开后无 active 项，方向键向下再回车才选中“候选一”
    expect(
      document.querySelector('[role=option][data-active], [role=option][aria-selected=true]'),
    ).toBeNull()
    expect(picked).toEqual([])
    fireEvent.keyDown(input, { key: 'ArrowDown', keyCode: 40 })
    fireEvent.keyDown(input, { key: 'Enter', keyCode: 13 })
    await waitFor(() => expect(picked.at(-1)).toBe('c1'))

    // 再次打开用鼠标点击切换到“候选二”
    fireEvent.mouseDown(input)
    const opts = await screen.findAllByText('候选二')
    fireEvent.click(opts.at(-1)!)
    await waitFor(() => expect(picked.at(-1)).toBe('c2'))

    // 清除按钮可清空选中项
    const clear = screen.getByRole('button', { name: msg.common.clear })
    fireEvent.click(clear)
    await waitFor(() => expect(picked.at(-1)).toBeUndefined())
  })
})
