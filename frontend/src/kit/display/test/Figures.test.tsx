// 一步的汇总（DESIGN.md「展示」）：第一个数字是结论，最大；失败不是零时才上色。
import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, expect, it } from 'vitest'
import { Figures, Trend } from '@/kit'

afterEach(cleanup)

const value = (label: string) => screen.getByText(label).nextElementSibling as HTMLElement

it('第一个数字最大，失败不是零时才是红的，没有的一项不占位', () => {
  const { rerender } = render(
    <Figures
      items={[
        { label: '通过率', value: '75%' },
        { label: '通过', value: 1200 },
        { label: '不通过', value: 2, tone: 'error' },
        false,
      ]}
    />,
  )
  expect(screen.getAllByRole('term')).toHaveLength(3)
  expect(value('通过率').className).toContain('text-num-sm')
  expect(value('通过').className).not.toContain('text-num-sm')
  expect(value('通过').textContent).toBe('1,200')
  expect(value('不通过').className).toContain('text-destructive')
  rerender(<Figures items={[{ label: '不通过', value: 0, tone: 'error' }]} />)
  expect(value('不通过').className).not.toContain('text-destructive')
})

it('变坏是红的，变好是绿的，持平是普通的字', () => {
  render(
    <>
      <Trend delta={2}>多了 2 次</Trend>
      <Trend delta={-1}>少了 1 次</Trend>
      <Trend delta={0}>持平</Trend>
    </>,
  )
  expect(screen.getByText('多了 2 次').className).toContain('text-destructive')
  expect(screen.getByText('少了 1 次').className).toContain('text-success')
  expect(screen.getByText('持平').className).toBe('')
})
