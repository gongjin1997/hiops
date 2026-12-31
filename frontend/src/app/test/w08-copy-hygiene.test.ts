import { readdirSync, readFileSync } from 'node:fs'
import { join, resolve, sep } from 'node:path'
import { describe, expect, it } from 'vitest'

describe('W08 界面文案洁净度与表单可选标注规范', () => {
  const root = resolve(process.cwd(), 'src')
  // 共享文案与随页面、组件存放的 JSON 使用同一规则。
  const copy = readdirSync(root, { recursive: true, encoding: 'utf8' }).flatMap((file) => {
    const path = file.split(sep).join('/')
    if (!path.endsWith('.json') && !(path.startsWith('i18n/zh-CN/') && path.endsWith('.ts')))
      return []
    return readFileSync(join(root, file), 'utf8')
      .split('\n')
      .map((line, index) => ({ at: path + ':' + (index + 1), text: line.trim() }))
      .filter(({ text }) => text && !text.startsWith('//') && !text.startsWith('*'))
  })

  it('文案字符串不含开发清单编号及“待后端”“暂未接入”字样', () => {
    expect(copy.filter(({ text }) => /\bP[0-8]-\d+\b|待后端|暂未接入/.test(text))).toEqual([])
  })

  it('表单字段文案不重复自带“（选填）”或“（可选）”', () => {
    expect(copy.filter(({ text }) => /选填|（可选）/.test(text))).toEqual([])
  })

  it('表单只给必填项加星号，不另画“（可选）”，也不靠 :has() 隐藏标注', () => {
    const css = readFileSync(resolve(process.cwd(), 'src/styles/globals.css'), 'utf8')
    expect(css).not.toContain(':has(')
    const form = readFileSync(resolve(process.cwd(), 'src/kit/form/form.tsx'), 'utf8')
    expect(form.replace('不在可选范围内', '')).not.toMatch(/可选|选填/)
  })
})
