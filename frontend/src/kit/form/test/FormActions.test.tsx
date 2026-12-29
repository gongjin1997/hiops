import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, expect, it } from 'vitest'

import { FormActions } from '@/kit'

afterEach(cleanup)
const row = () => screen.getByText('保存').parentElement!.className

it('整张卡片一段设置时停在底边', () => {
  render(<FormActions>{<span>保存</span>}</FormActions>)
  expect(row()).toContain('sticky')
})

it('几段设置各自保存时留在自己那一段，不停在底边', () => {
  render(<FormActions section>{<span>保存</span>}</FormActions>)
  expect(row()).not.toContain('sticky')
})
