import * as React from 'react'
import { EMPTY } from '@/lib/format'

/** 组件的值写在这些属性里：时间、大小、路径、编号用 value，时长用 seconds，人用 name 和 username。 */
const VALUE_PROPS = ['value', 'seconds', 'name', 'username'] as const

const none = (v: unknown) => v === null || v === undefined || v === '' || v === false

/**
 * 这一格是不是没有值：空、“—”，或只包着它们的元素。手机卡片据此省掉空的一行。
 * 只认得写在属性里的值；自定义组件里面算出来的认不出，照常显示。
 */
export function isBlank(node: React.ReactNode): boolean {
  if (none(node) || node === true) return true
  if (typeof node === 'string') return !node.trim() || node.trim() === EMPTY
  if (Array.isArray(node)) return node.every(isBlank)
  if (!React.isValidElement(node)) return false
  const props = node.props as Record<string, unknown>
  if ('children' in props) return isBlank(props.children as React.ReactNode)
  if (typeof node.type === 'string') return false
  // 行内操作：一个能做的都没有
  if (Array.isArray(props.actions)) return !props.actions.some(Boolean)
  const given = VALUE_PROPS.filter((k) => k in props)
  return given.length > 0 && given.every((k) => none(props[k]))
}
