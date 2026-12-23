import { act, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { confirm, ConfirmHost } from '@/components/common/confirm'
import { Can } from '@/components/common/misc'
import { SearchInput } from '@/components/common/search-input'
import { useAuthStore } from '@/stores/auth'
import { renderUI } from '@/test/utils'

describe('confirm', () => {
  it('点确定返回 true，点取消返回 false', async () => {
    renderUI(<ConfirmHost />)
    let p!: Promise<boolean>
    act(() => {
      p = confirm({ title: '删除吗？' })
    })
    await userEvent.click(await screen.findByRole('button', { name: '确定' }))
    await expect(p).resolves.toBe(true)

    act(() => {
      p = confirm({ title: '再问一次' })
    })
    await userEvent.click(await screen.findByRole('button', { name: '取消' }))
    await expect(p).resolves.toBe(false)
  })

  it('需要输入名称才能确认', async () => {
    renderUI(<ConfirmHost />)
    act(() => {
      void confirm({ title: '删除生产库？', danger: true, typeToConfirm: 'db-prod' })
    })
    const btn = await screen.findByRole('button', { name: '删除' })
    expect(btn).toBeDisabled()
    await userEvent.type(screen.getByRole('textbox'), 'db-prod')
    expect(btn).toBeEnabled()
  })

  it('onConfirm 失败时不关闭', async () => {
    renderUI(<ConfirmHost />)
    const onConfirm = vi.fn().mockRejectedValue(new Error('x'))
    act(() => {
      void confirm({ title: '提交？', onConfirm })
    })
    await userEvent.click(await screen.findByRole('button', { name: '确定' }))
    await waitFor(() => expect(onConfirm).toHaveBeenCalled())
    expect(screen.getByText('提交？')).toBeInTheDocument()
  })
})

describe('SearchInput', () => {
  it('回车立即搜索，清除按钮清空', async () => {
    const onSearch = vi.fn()
    renderUI(<SearchInput onSearch={onSearch} delay={10_000} />)
    const input = screen.getByPlaceholderText('搜索')
    await userEvent.type(input, ' web {enter}')
    expect(onSearch).toHaveBeenLastCalledWith('web')
    await userEvent.click(screen.getByLabelText('清除'))
    expect(onSearch).toHaveBeenLastCalledWith('')
    expect(input).toHaveValue('')
  })
})

describe('Can', () => {
  it('按权限渲染', () => {
    useAuthStore.setState({ permissions: ['host:read'] })
    renderUI(
      <>
        <Can perm="host:read">可以看</Can>
        <Can perm="host:delete" fallback={<span>没权限</span>}>
          可以删
        </Can>
      </>,
    )
    expect(screen.getByText('可以看')).toBeInTheDocument()
    expect(screen.getByText('没权限')).toBeInTheDocument()
    expect(screen.queryByText('可以删')).not.toBeInTheDocument()
  })
})
