// 分区标题（DESIGN.md「按钮」「表格」）：右侧的操作由底座排成一组并给小号，页面不用自己包一层排间距，也不写 size。
import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, expect, it } from 'vitest'
import { Button } from '@/kit'
import { SectionTitle } from '@/kit'

afterEach(cleanup)

it('标题是带 id 的标题元素，没有操作时不多出右侧容器', () => {
  const { container } = render(<SectionTitle id="basic">基本信息</SectionTitle>)
  const heading = screen.getByRole('heading', { name: '基本信息' })
  expect(heading.id).toBe('basic')
  expect(heading.parentElement?.children).toHaveLength(1)
  expect(container.querySelectorAll('div')).toHaveLength(1)
})

it('几个操作排在同一组里，和标题分在两端，不写 size 的按钮给小号，写了的以写的为准', () => {
  render(
    <>
      <SectionTitle
        extra={
          <>
            <Button>刷新</Button>
            <Button>新建</Button>
            <Button size="default">导出</Button>
          </>
        }
      >
        主机
      </SectionTitle>
    </>,
  )
  const heading = screen.getByRole('heading', { name: '主机' })
  const refresh = screen.getByRole('button', { name: '刷新' })
  const create = screen.getByRole('button', { name: '新建' })
  const exportBtn = screen.getByRole('button', { name: '导出' })
  // 三个按钮同一个父元素，这一组是标题的兄弟：两端对齐时不会被拉散到中间
  expect(refresh.parentElement).toBe(create.parentElement)
  expect(exportBtn.parentElement).toBe(create.parentElement)
  expect(create.parentElement?.parentElement).toBe(heading.parentElement)
  expect(refresh.className).toContain('h-8')
  expect(create.className).toContain('h-8')
  expect(exportBtn.className).toContain('h-9')
})

it('一句说明写在标题下面，读屏读标题时不带上它', () => {
  render(<SectionTitle hint="保存后所有设备上的登录同时失效">修改密码</SectionTitle>)
  const heading = screen.getByRole('heading', { name: '修改密码' })
  expect(heading.nextElementSibling?.textContent).toBe('保存后所有设备上的登录同时失效')
})
