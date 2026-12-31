// 状态点与状态标签（DESIGN.md「颜色」「状态与进度」）：五种类别都有文字，不只靠颜色；标签文字在浅底上、两套主题里都达到 WCAG AA（≥ 4.5:1）。
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it } from 'vitest'
import { Status, StatusDot, StatusTag, Tag } from '@/kit'

afterEach(cleanup)

const TONES = [
  ['neutral', '未开始'],
  ['success', '成功'],
  ['warning', '待处理'],
  ['error', '失败'],
  ['processing', '进行中'],
] as const

const css = readFileSync(resolve(process.cwd(), 'src/styles/globals.css'), 'utf8')
const theme = {
  浅色: css.slice(css.indexOf(':root {'), css.indexOf('.dark {')),
  深色: css.slice(css.indexOf('.dark {')),
}
/** 令牌（HSL 三元组）的相对亮度 */
function luminance(name: string, mode: keyof typeof theme) {
  const m = new RegExp(`--${name}: ([\\d.]+) ([\\d.]+)% ([\\d.]+)%`).exec(theme[mode])
  if (!m) throw new Error(`${mode}没有令牌 ${name}`)
  const [h, s, l] = [Number(m[1]), Number(m[2]) / 100, Number(m[3]) / 100]
  const a = s * Math.min(l, 1 - l)
  const rgb = [0, 8, 4].map((n) => {
    const k = (n + h / 30) % 12
    const v = l - a * Math.max(-1, Math.min(k - 3, 9 - k, 1))
    return v <= 0.03928 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4
  })
  return 0.2126 * rgb[0] + 0.7152 * rgb[1] + 0.0722 * rgb[2]
}
function contrast(fg: string, bg: string, mode: keyof typeof theme) {
  const [a, b] = [luminance(fg, mode), luminance(bg, mode)]
  return (Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05)
}

describe('StatusDot 与 StatusTag', () => {
  it('五种类别都是圆点加文字', () => {
    const { container } = render(
      <>
        {TONES.map(([tone, label]) => (
          <StatusDot key={tone} tone={tone}>
            {label}
          </StatusDot>
        ))}
      </>,
    )
    for (const [tone, label] of TONES) {
      expect(screen.getByText(label)).toBeTruthy()
      expect(container.querySelectorAll(`[data-tone=${tone}]`)).toHaveLength(1)
    }
  })

  it('标签带图标，icon={false} 时只有文字', () => {
    render(
      <>
        <StatusTag tone="success">成功</StatusTag>
        <StatusTag tone="neutral" icon={false}>
          自定义
        </StatusTag>
      </>,
    )
    const tag = (text: string) => screen.getByText(text).closest('[data-tone]')!
    expect(tag('成功').querySelector('svg')).not.toBeNull()
    expect(tag('自定义').querySelector('svg')).toBeNull()
  })

  it('标题旁的状态不铺底，分类标签才铺底，两种放在一起不会认错', () => {
    render(
      <>
        <StatusTag tone="error">失败</StatusTag>
        <Tag hue="violet">补丁升级</Tag>
      </>,
    )
    expect(screen.getByText('失败').closest('[data-tone]')!.className).not.toMatch(/\bbg-/)
    expect(screen.getByText('补丁升级').closest('[data-tag]')!.className).toMatch(/\bbg-/)
  })

  it('次要的状态列写 quiet：正常的只有文字，不正常的才有圆点', () => {
    const { container } = render(
      <>
        <Status quiet domain="hostLifecycle" value="active" />
        <Status quiet domain="hostLifecycle" value="maintenance" />
      </>,
    )
    expect(container.textContent).toBe('使用中维护中')
    const dots = [...container.querySelectorAll('[data-tone]')]
    expect(dots.map((d) => d.getAttribute('data-tone'))).toEqual(['warning'])
  })

  it.each(['浅色', '深色'] as const)('%s主题里各状态的文字和浅底对比度都 ≥ 4.5:1', (mode) => {
    for (const name of ['success', 'warning', 'info', 'destructive'])
      expect(contrast(name, `${name}-soft`, mode), name).toBeGreaterThanOrEqual(4.5)
    expect(contrast('muted-foreground', 'muted', mode), 'muted').toBeGreaterThanOrEqual(4.5)
    expect(contrast('muted-foreground', 'card', mode), '次要文字').toBeGreaterThanOrEqual(4.5)
  })
})
