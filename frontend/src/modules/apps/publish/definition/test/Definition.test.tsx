import { it, expect, vi } from 'vitest'
import { fireEvent, render, screen } from '@testing-library/react'
import { saveFile } from '@/lib/download'
import example from '../../../../../../../docs/examples/foundation.yaml?raw'
import { Definition } from '../Definition'
import L from '../messages.json'

vi.mock('@/domain/Code/Code', () => import('@/testing/code'))
vi.mock('@/lib/download', () => ({ saveFile: vi.fn() }))

it('下载发行包中的原始示例，不覆盖未保存的编排', async () => {
  const apply = vi.fn()
  const spec = { name: '我的模板', steps: [] }
  render(<Definition spec={spec} apply={apply} />)
  fireEvent.click(screen.getByText(L.open))
  fireEvent.click(await screen.findByText(L.example))
  expect(saveFile).toHaveBeenCalledWith(example, 'foundation.yaml', 'application/yaml')
  expect(apply).not.toHaveBeenCalled()
  expect(screen.getByLabelText<HTMLTextAreaElement>(L.text).value).toContain('我的模板')
})
