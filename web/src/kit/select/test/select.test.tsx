import { render, screen } from '@testing-library/react'
import { expect, it, vi } from 'vitest'
import { Select } from '../select'

it('空字符串是选项里的一项时显示那一项，不是没选', () => {
  const options = [
    { value: '', label: '全部节点' },
    { value: 'a', label: '节点一' },
  ]
  const { container, rerender } = render(
    <Select aria-label="范围" clearable options={options} value="" />,
  )
  expect(container.textContent).toContain('全部节点')
  // “全部”本来就是没有限制，不再给清除按钮
  expect(screen.queryByRole('button')).toBeNull()
  rerender(<Select aria-label="范围" options={options.slice(1)} value="" placeholder="选择节点" />)
  expect(container.textContent).toContain('选择节点')
})

it('下拉自己的属性不落到输入框上', () => {
  const warn = vi.spyOn(console, 'error').mockImplementation(() => {})
  render(
    <Select aria-label="范围" searchable={false} data-field="scope" options={[]} value={null} />,
  )
  const input = screen.getByRole('combobox', { name: '范围' })
  expect(input.hasAttribute('searchable')).toBe(false)
  expect(input.dataset.field).toBe('scope')
  expect(warn).not.toHaveBeenCalled()
  warn.mockRestore()
})
