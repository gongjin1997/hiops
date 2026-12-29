import { render, screen } from '@testing-library/react'
import { expect, it } from 'vitest'
import { msg } from '@/i18n'
import { TimeSeries } from '../TimeSeries'

it('零是有效采样，只有全部缺测才显示空态', () => {
  const samples = (v: number | null) => (
    <TimeSeries
      asTable
      x={['2026-12-28', '2026-12-29']}
      series={[{ name: '成功率', data: [null, v] }]}
      ariaLabel="作业成功率"
    />
  )
  const { rerender } = render(samples(null))
  expect(screen.getByText(msg.common.chartEmpty)).toBeTruthy()
  rerender(samples(0))
  expect(screen.getByRole('table', { name: '作业成功率' })).toBeTruthy()
  expect(screen.getByRole('cell', { name: '0' })).toBeTruthy()
  expect(screen.getByRole('cell', { name: msg.common.empty })).toBeTruthy()
})
