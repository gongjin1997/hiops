import { useState } from 'react'
import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, expect, it } from 'vitest'

import { StepActions, StepActionSlot } from '../sections/StepActions'

afterEach(cleanup)

function Page() {
  const [slot, setSlot] = useState<HTMLElement | null>(null)
  return (
    <>
      <header>
        <span ref={setSlot} />
      </header>
      <StepActionSlot value={slot}>
        <main>
          <StepActions>
            <button>生成计划</button>
          </StepActions>
        </main>
      </StepActionSlot>
    </>
  )
}

it('步骤的主操作画到卡片头里，内容多长都在同一个位置', () => {
  render(<Page />)
  expect(screen.getByRole('button', { name: '生成计划' }).closest('header')).toBeTruthy()
})

it('没有卡片头时画在内容里', () => {
  render(
    <StepActions>
      <button>生成计划</button>
    </StepActions>,
  )
  expect(screen.getByRole('button', { name: '生成计划' })).toBeTruthy()
})
