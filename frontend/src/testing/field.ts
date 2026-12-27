import { expect } from 'vitest'
import { waitFor } from '@testing-library/react'

/** 路径写法统一：parameters.1.source、parameters_1_source 都认 */
const norm = (name = '') => name.replace(/[^\w]+/g, '_')

/** 按表单字段名取它的输入控件。字段的 id 每张表单各不相同，测试一律用字段名找。 */
export function fieldEl<T extends HTMLElement = HTMLInputElement>(
  name: string,
  root: ParentNode = document,
): T | null {
  const item = Array.from(root.querySelectorAll<HTMLElement>('[data-form-field]')).find(
    (el) => norm(el.dataset.formField) === norm(name),
  )
  // 多选下拉里每个已选项都带移除按钮，所以先找能填的，再找按钮类的
  const el =
    item?.querySelector('input:not([type="hidden"]):not([aria-hidden="true"]), textarea') ??
    item?.querySelector('[role="switch"], [role="checkbox"], button')
  return (el ?? null) as T | null
}

/** 等焦点落到出错的字段上，并核对它标了红、读屏能念到错误文字。 */
export async function expectFieldFocus(name: string): Promise<void> {
  await waitFor(
    () => {
      const el = fieldEl(name)
      expect(el).toBeTruthy()
      expect(document.activeElement).toBe(el)
      expect(el!.getAttribute('aria-invalid')).toBe('true')
      const ids = el!.getAttribute('aria-describedby')?.split(' ') ?? []
      expect(ids.some((id) => document.getElementById(id)?.hasAttribute('data-field-error'))).toBe(
        true,
      )
    },
    { timeout: 2500 },
  )
}
