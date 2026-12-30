import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { ErrorState, FailureNotice, PageLoading } from '@/kit'
import { MemoryRouter } from '@/lib/router'
import { ApiError } from '@/lib/request/errors'

afterEach(cleanup)

const fail = (id: string, reason?: string) => ({ id, name: `app-${id}`, reason })

it('原因一样的失败只写一遍原因，名称排在一起，点名称看那一个', () => {
  const pick = vi.fn()
  render(
    <FailureNotice
      total={4}
      items={[fail('1', '端口被占用'), fail('2', '端口被占用'), fail('3', '磁盘满了'), fail('4')]}
      onSelect={pick}
    />,
  )
  expect(screen.getAllByText('端口被占用')).toHaveLength(1)
  const same = screen.getByText('端口被占用').closest('li')!
  expect(same.textContent).toContain('app-1')
  expect(same.textContent).toContain('app-2')
  expect(screen.getAllByRole('listitem')).toHaveLength(3)
  fireEvent.click(screen.getByText('app-3'))
  expect(pick).toHaveBeenCalledWith('3')
})

it('读取失败写原因、给重试，其他出路排在重试左边', () => {
  const retry = vi.fn()
  render(
    <ErrorState
      error={new Error('x')}
      description="交付台账读取失败"
      onRetry={retry}
      actions={<button type="button">只看本环境</button>}
    />,
  )
  expect(screen.getByRole('alert').textContent).toContain('交付台账读取失败')
  expect(screen.getAllByRole('button').map((b) => b.textContent)).toEqual(['只看本环境', '重试'])
  fireEvent.click(screen.getByText('重试'))
  expect(retry).toHaveBeenCalledOnce()
})

it('没权限时不给重试，其他出路还在', () => {
  render(
    <ErrorState
      error={new ApiError(403, '只能看本环境')}
      onRetry={vi.fn()}
      actions={<button type="button">只看本环境</button>}
    />,
  )
  expect(screen.queryByText('重试')).toBeNull()
  expect(screen.getByText('没有权限查看')).toBeTruthy()
  expect(screen.getByRole('button', { name: '只看本环境' })).toBeTruthy()
})

it('详情页的加载样子分左右两栏', () => {
  render(<PageLoading split />, { wrapper: MemoryRouter })
  expect(screen.getAllByRole('status')).toHaveLength(2)
})
