import { useState } from 'react'
import { afterEach, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen } from '@testing-library/react'
import { OptionCards, RadioGroup, Segmented } from '@/kit'

afterEach(cleanup)

function tap(target: HTMLElement, key: string) {
  fireEvent.keyDown(target, { key })
  fireEvent.keyUp(target, { key })
}

it('轻触方向键，选中和焦点同步，跳过禁用项并首尾循环', () => {
  const changed = vi.fn()
  function Scene() {
    const [value, set] = useState('deploy')
    return (
      <OptionCards
        label="场景"
        value={value}
        onChange={(next) => {
          changed(next)
          set(next)
        }}
        options={[
          { title: '全量部署', value: 'deploy' },
          { title: '补丁升级', value: 'upgrade', disabled: true },
          { title: '规格扩容', value: 'scaleOut' },
        ]}
      />
    )
  }
  render(<Scene />)
  const [first, , last] = screen.getAllByRole('radio')
  act(() => first.focus())
  tap(first, 'ArrowRight')
  expect(document.activeElement).toBe(last)
  expect(last.getAttribute('aria-checked')).toBe('true')
  tap(last, 'ArrowDown')
  expect(document.activeElement).toBe(first)
  expect(first.getAttribute('aria-checked')).toBe('true')
  tap(first, 'ArrowUp')
  expect(changed.mock.calls).toEqual([['scaleOut'], ['deploy'], ['scaleOut']])
})

it('分段切换保留纵向滚动，组合表单只回传原始类型一次', () => {
  const pick = vi.fn()
  render(
    <>
      <Segmented value={1} onChange={pick} options={[1, 2]} />
      <RadioGroup
        value={false}
        onChange={pick}
        options={[
          { value: true, label: '是' },
          { value: false, label: '否' },
        ]}
      />
    </>,
  )
  const [one, two, yes, no] = screen.getAllByRole('radio')
  act(() => one.focus())
  tap(one, 'ArrowDown')
  expect(pick).not.toHaveBeenCalled()
  tap(one, 'ArrowLeft')
  expect(document.activeElement).toBe(two)
  act(() => no.focus())
  tap(no, 'ArrowUp')
  expect(document.activeElement).toBe(yes)
  expect(pick.mock.calls).toEqual([[2], [true]])
})
