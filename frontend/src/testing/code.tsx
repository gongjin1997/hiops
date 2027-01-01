// 只在验证表单输入、草稿和请求的测试中替换编辑器，不加载浏览器内的代码编辑器。
import type { ComponentProps } from 'react'
import type * as Code from '@/domain/Code/Code'
export function CodeEditor({
  value,
  language,
  ariaLabel,
  readOnly,
  onChange,
}: ComponentProps<typeof Code.CodeEditor>) {
  return (
    <textarea
      data-language={language}
      lang={language}
      aria-label={ariaLabel}
      value={value}
      readOnly={readOnly}
      onChange={(e) => onChange?.(e.target.value)}
    />
  )
}
export function CodeViewer({ value, language, ariaLabel }: ComponentProps<typeof Code.CodeViewer>) {
  return (
    <pre aria-label={ariaLabel} data-language={language}>
      {value}
    </pre>
  )
}
export function DiffViewer({ before, after }: ComponentProps<typeof Code.DiffViewer>) {
  return (
    <>
      <pre>{before}</pre>
      <pre>{after}</pre>
    </>
  )
}
