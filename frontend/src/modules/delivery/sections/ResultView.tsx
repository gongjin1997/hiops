import { useEffect, useId, useState } from 'react'
import { msg } from '@/i18n'
import { Segmented } from '@/kit'
import { localPage } from '@/lib/list'
import s from '../delivery.module.css'

// 同一步可同时显示计划、预检或豁免。页码按表保存，统计和操作仍使用完整数据。
// 从待办、蜂窝或失败提示进入时先显示目标页，随后可自行翻页，轮询不抢焦点。
export function useResultPage<T extends { id: string }>(items: T[], scope = '', focus?: string) {
  const marker = useId()
  const [cursor, setCursor] = useState({ scope, focus, page: 0, pageSize: 20 })
  const { pageSize } = cursor
  if (cursor.scope !== scope || cursor.focus !== focus)
    setCursor({ scope, focus, page: 0, pageSize })
  const index = focus && !cursor.page ? items.findIndex((it) => it.id === focus) : -1
  const page = cursor.page || Math.floor(Math.max(0, index) / pageSize) + 1
  const table = localPage(
    {
      page,
      pageSize,
      setPage: (page, size = pageSize) => setCursor({ scope, focus, page, pageSize: size }),
    },
    items,
  )
  const current = focus && table.data?.some((it) => it.id === focus) ? focus : undefined
  useEffect(() => {
    if (!current) return
    const row = document.getElementById(marker)
    row?.focus({ preventScroll: true })
    row?.scrollIntoView?.({ block: 'center', inline: 'nearest' })
  }, [marker, current, scope])
  return {
    ...table,
    rowKey: (r: T) => r.id,
    ...(current
      ? {
          rowClassName: (r: T) => (r.id === current ? s.locatedItem : ''),
          onRow: (r: T) =>
            r.id === current ? { id: marker, tabIndex: -1, 'aria-current': true } : {},
        }
      : {}),
  }
}

export type ResultView = 'table' | 'hex'
export function ResultSwitch({
  view,
  change,
}: {
  view: ResultView
  change: (v: ResultView) => void
}) {
  const D = msg.delivery.precheck
  return (
    <Segmented
      size="sm"
      value={view}
      onChange={(v) => change(v === 'hex' ? 'hex' : 'table')}
      options={[
        { value: 'table', label: D.viewTable },
        { value: 'hex', label: D.viewHex },
      ]}
    />
  )
}
