import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, expect, it } from 'vitest'
import { msg } from '@/i18n'
import { ActorTime, Person } from '@/kit'
import { formatTime } from '@/lib/format'
import { currentSiteTimezone } from '@/lib/format/site'

afterEach(cleanup)

it('窄列保留更新人姓名与现场完整时间，姓名过长可查看全名', () => {
  const at = '2026-12-27T15:23:46Z'
  const { rerender, container } = render(<ActorTime actor="initial-admin" at={at} />)
  expect(screen.getByText(msg.audit.initialAdmin)).toBeTruthy()
  expect(container.querySelector('time')?.textContent).toBe(formatTime(at, currentSiteTimezone()))
  const name = '一线平台研发交付与环境维护班组'
  rerender(<ActorTime actor={name} at={at} />)
  expect(screen.getByTitle(name).textContent).toBe(name)
  rerender(<ActorTime actor="" at={null} />)
  expect(screen.getAllByText(msg.common.empty)).toHaveLength(2)
})

it('账号标识显示成中文，人员目录提供的姓名和登录名保留原文', () => {
  const { rerender } = render(<Person name=" initial-admin " />)
  expect(screen.getByText(msg.audit.initialAdmin)).toBeTruthy()
  rerender(<Person name="initial-admin" username="dev" />)
  expect(screen.getByText('initial-admin')).toBeTruthy()
  expect(screen.getByText('dev')).toBeTruthy()
  rerender(<Person username="orders" />)
  expect(screen.getByText("orders")).toBeTruthy()
  rerender(<Person />)
  expect(screen.getByText(msg.common.empty)).toBeTruthy()
})
