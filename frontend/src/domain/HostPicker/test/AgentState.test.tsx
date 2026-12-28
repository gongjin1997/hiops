import { afterEach, expect, it } from 'vitest'
import { cleanup, render, screen } from '@testing-library/react'

import { msg } from '@/i18n'
import { AgentState } from '../AgentState'

const T = msg.assets.hostPicker

afterEach(cleanup)

it('主机通道按连接状态显示，停用优先于上次心跳', () => {
  const host = { nodeId: 'node', nodeOnline: true } as const
  const { rerender } = render(<AgentState host={host} />)
  const check = (title: string, label: string, tone: string) => {
    const state = screen.getByTitle(title)
    expect(state.textContent).toBe(label)
    expect(state.querySelector('[data-tone]')?.getAttribute('data-tone')).toBe(tone)
    expect(state.querySelector('svg')).toBeNull()
  }
  check(T.agentOnline, '在线', 'success')
  rerender(<AgentState host={{ ...host, nodeOnline: false }} />)
  check(T.agentOffline, '离线', 'error')
  rerender(<AgentState host={{ ...host, nodeDisabled: true }} />)
  check(T.agentDisabled, '已停用', 'neutral')
  rerender(<AgentState host={{ nodeOnline: false }} />)
  expect(screen.getByText(msg.assets.access.none)).toBeTruthy()
  expect(screen.queryByTitle(T.agentOffline)).toBeNull()
})
