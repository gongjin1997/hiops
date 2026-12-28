import * as React from 'react'
import type { ToolbarProps } from './toolbar'

/** 草稿按条件存成文字；没改过的条件不在里面 */
type Draft = Record<string, string>

const packRange = (v: { range?: string; from?: string; to?: string }) =>
  [v.range, v.from, v.to].some(Boolean)
    ? JSON.stringify([v.range ?? '', v.from ?? '', v.to ?? ''])
    : ''
const unpackRange = (text: string) => {
  const [range, from, to] = text ? (JSON.parse(text) as string[]) : []
  return { range: range || undefined, from: from || undefined, to: to || undefined }
}

/**
 * 工具栏上的查询条件。改条件只改草稿，点“查询”或在输入框里回车才一起生效；“重置”清空条件并立即生效。
 * 外面的条件变了（浏览器后退、空状态里的“清除筛选”），草稿跟着换成新的。
 * 必选的范围（required）决定整页是哪份数据，选中就换，不进草稿。
 */
export function useConditions(props: ToolbarProps) {
  const { search, filters = [], moreFields = [], range, filtered, onReset, onRefresh } = props
  const list: { key: string; value: string; apply: (v: string) => void }[] = [
    ...(search ? [{ key: 'q', value: search.value, apply: search.onChange }] : []),
    ...filters
      .filter((f) => !f.required)
      .map((f) => ({
        key: `filter.${f.key}`,
        value: f.value ?? '',
        apply: (v: string) => f.onChange(v || undefined),
      })),
    ...moreFields.map((f) => ({ key: `more.${f.key}`, value: f.value, apply: f.onChange })),
    // 时间排在最后：换别的条件会清掉翻页时冻结的起止时间，新选的时间要在那之后写
    ...(range
      ? [
          {
            key: 'range',
            value: packRange(range),
            apply: (v: string) => range.onChange(unpackRange(v)),
          },
        ]
      : []),
  ]
  const applied = JSON.stringify(list.map((c) => c.value))
  const [state, setState] = React.useState<{ applied: string; draft: Draft }>({
    applied,
    draft: {},
  })
  if (state.applied !== applied) setState({ applied, draft: {} })
  const draft = state.applied === applied ? state.draft : {}

  const at = (key: string, value: string) => draft[key] ?? value
  const set = (key: string, value: string) =>
    setState((s) => ({ ...s, draft: { ...s.draft, [key]: value } }))
  const changed = list.filter((c) => at(c.key, c.value).trim() !== c.value.trim())
  const active = filtered || list.some((c) => c.value)

  return {
    /** 有没有条件；没有就不出“查询”和“重置” */
    any: list.length > 0,
    /** 改了还没查 */
    dirty: changed.length > 0,
    /** 有条件在生效，或有草稿可清 */
    resettable: active || Object.values(draft).some(Boolean),
    /** 收在“更多筛选”里的条件有没有改动 */
    dirtyIn: (keys: string[]) => changed.some((c) => keys.includes(c.key)),
    /** 条件没改时再点一次“查询”，就是重新读一遍 */
    submit: () => {
      if (changed.length) changed.forEach((c) => c.apply(at(c.key, c.value).trim()))
      else onRefresh?.()
    },
    reset: () => {
      setState((s) => ({ ...s, draft: {} }))
      if (!active) return
      if (onReset) onReset()
      else list.forEach((c) => c.value && c.apply(''))
    },
    search: search && {
      ...search,
      value: at('q', search.value),
      onChange: (v: string) => set('q', v),
    },
    filters: filters.map((f) =>
      f.required
        ? f
        : {
            ...f,
            value: at(`filter.${f.key}`, f.value ?? '') || undefined,
            onChange: (v: string | undefined) => set(`filter.${f.key}`, v ?? ''),
          },
    ),
    moreFields: moreFields.map((f) => ({
      ...f,
      value: at(`more.${f.key}`, f.value),
      onChange: (v: string) => set(`more.${f.key}`, v),
    })),
    range: range && {
      ...range,
      ...unpackRange(at('range', packRange(range))),
      onChange: (v: Parameters<typeof range.onChange>[0]) => set('range', packRange(v)),
    },
  }
}

export type Conditions = ReturnType<typeof useConditions>
