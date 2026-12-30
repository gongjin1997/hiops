// 描述列表（DESIGN.md「展示」）：跟在值后面的说明走 hint，由底座和值隔开；空值写“—”。
import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, expect, it } from 'vitest'
import { DescriptionList } from '@/kit'

afterEach(cleanup)

it('hint 跟在值后面、和值分成两个元素排在一组里，不再拼成“3 / 3仅含本次返回的节点”', () => {
  render(
    <DescriptionList
      items={[
        { label: '本页在线节点', value: '3 / 3', hint: '仅含本次返回的节点' },
        { label: '本页主控', value: 0, hint: '登记记录，未探测应答' },
        { label: '说明', value: undefined },
      ]}
    />,
  )
  const value = screen.getByText('3 / 3')
  const hint = screen.getByText('仅含本次返回的节点')
  expect(value).not.toBe(hint)
  expect(value.closest('dd')).toBe(hint.closest('dd'))
  // 数字 0 照常显示，不当成空值
  expect(screen.getByText('0')).toBeTruthy()
  expect(screen.getByText('—')).toBeTruthy()
})

it('inline 排成一行，没有值的项不写就不占位置', () => {
  const { container } = render(
    <DescriptionList
      layout="inline"
      items={[{ label: '退出码', value: 1 }, false, { label: '尝试', value: '1/3' }]}
    />,
  )
  expect(container.querySelector('dl')!.className).toContain('flex-wrap')
  expect(container.querySelectorAll('dt')).toHaveLength(2)
})
