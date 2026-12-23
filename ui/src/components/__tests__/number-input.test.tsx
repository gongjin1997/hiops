import { screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import * as React from 'react'
import { describe, expect, it, vi } from 'vitest'
import { NumberInput } from '@/components/common/number-input'
import { renderUI } from '@/test/utils'

function Num({ onChange }: { onChange: (v: number | null) => void }) {
  const [v, setV] = React.useState<number | null>(5)
  return (
    <NumberInput
      value={v}
      min={1}
      max={10}
      onChange={(n) => {
        setV(n)
        onChange(n)
      }}
    />
  )
}

describe('NumberInput', () => {
  it('方向键加减，失焦时限制在范围内，清空返回 null', async () => {
    const spy = vi.fn()
    renderUI(<Num onChange={spy} />)
    const input = screen.getByRole('spinbutton')
    await userEvent.click(input)
    await userEvent.keyboard('{ArrowUp}')
    expect(spy).toHaveBeenLastCalledWith(6)
    await userEvent.clear(input)
    await userEvent.type(input, '99')
    await userEvent.tab()
    expect(spy).toHaveBeenLastCalledWith(10)
    await userEvent.clear(input)
    await userEvent.tab()
    expect(spy).toHaveBeenLastCalledWith(null)
  })
})
