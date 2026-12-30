import { renderHook } from '@testing-library/react'
import { expect, it } from 'vitest'
import { useIntent } from '../intent'

it('未确认的部署在重绘后复用请求编号，改环境、改目标或已收到回执时换号', () => {
  const { result, rerender } = renderHook(useIntent)
  const start = () => result.current.key('lab', 'retry', { nodeIds: ['node-1'] })
  const key = start()
  rerender()
  expect(start()).toBe(key)
  expect(result.current.key('lab', 'retry', { nodeIds: ['node-2'] })).not.toBe(key)
  const current = start()
  expect(result.current.key('other', 'retry', { nodeIds: ['node-1'] })).not.toBe(current)
  const accepted = start()
  result.current.reset()
  expect(start()).not.toBe(accepted)
})
