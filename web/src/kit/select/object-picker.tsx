import * as React from 'react'
import { Button } from '@/components/ui/button'
import { msg } from '@/i18n'
import { Tag } from '../display/status'
import { Drawer } from '../overlay/modal'
import { DataTable, type DataTableProps } from '../table/data-table'

export interface ObjectPickerProps<T> {
  /** 抽屉标题，如“选择主机” */
  title: React.ReactNode
  value: string[]
  onChange: (ids: string[], rows: T[]) => void
  /** 已选项在字段里的显示名 */
  labelOf: (id: string) => React.ReactNode
  /** 抽屉里的表格（勾选由选择器提供） */
  table: Omit<DataTableProps<T>, 'selection' | 'variant' | 'id'>
  single?: boolean
  rowDisabled?: (row: T) => boolean
  disabled?: boolean
  /** 字段里最多列出几个，其余写“等 N 项” */
  maxTags?: number
  placeholder?: React.ReactNode
  size?: 720 | 960
}

/** 要看多列信息才能选、或一次选很多个时：字段显示已选的摘要，点“选择”在抽屉里用表格挑。 */
export function ObjectPicker<T extends object>({
  title,
  value,
  onChange,
  labelOf,
  table,
  single,
  rowDisabled,
  disabled,
  maxTags = 6,
  placeholder,
  size = 960,
}: ObjectPickerProps<T>) {
  const [open, setOpen] = React.useState(false)
  const [draft, setDraft] = React.useState<React.Key[]>([])
  // 翻过页的行也要记住，确定时一起带回
  const [known, setKnown] = React.useState<Map<string, T>>(new Map())
  const remember = (keys: React.Key[]) => {
    const next = new Map(known)
    for (const row of table.data ?? [])
      if (keys.includes(table.rowKey(row))) next.set(table.rowKey(row), row)
    setKnown(next)
    return next
  }
  const emit = (ids: string[], from: Map<string, T>) =>
    onChange(
      ids,
      ids.map((id) => from.get(id)).filter((r): r is T => !!r),
    )
  const shown = value.slice(0, maxTags)
  return (
    <>
      <div className="flex min-h-9 flex-wrap items-center gap-2 text-sm">
        {value.length === 0 ? (
          <span className="text-muted-foreground">{placeholder ?? msg.common.noOptions}</span>
        ) : (
          <>
            {shown.map((id) => {
              const name = labelOf(id)
              return (
                <Tag
                  key={id}
                  removeLabel={`${msg.common.remove} ${typeof name === 'string' ? name : id}`}
                  onRemove={
                    disabled
                      ? undefined
                      : () =>
                          emit(
                            value.filter((v) => v !== id),
                            known,
                          )
                  }
                >
                  {name}
                </Tag>
              )
            })}
            {value.length > shown.length && (
              <span className="text-13 text-muted-foreground">
                {msg.common.select.picked(value.length)}
              </span>
            )}
          </>
        )}
        <Button
          variant="outline"
          size="sm"
          disabled={disabled}
          onClick={() => {
            setDraft(value)
            setOpen(true)
          }}
        >
          {msg.common.select.pick}
        </Button>
      </div>
      <Drawer
        open={open}
        title={title}
        size={size}
        onClose={() => setOpen(false)}
        bodyClassName="flex flex-col p-0"
        footer={
          <>
            <span className="mr-auto text-13 tabular-nums text-muted-foreground">
              {msg.common.select.picked(draft.length)}
            </span>
            <Button variant="outline" onClick={() => setOpen(false)}>
              {msg.common.cancel}
            </Button>
            <Button
              onClick={() => {
                emit(draft.map(String), remember(draft))
                setOpen(false)
              }}
            >
              {msg.common.ok}
            </Button>
          </>
        }
      >
        <DataTable<T>
          {...table}
          variant="bare"
          selection={{
            selected: draft,
            onChange: (keys) => {
              const next = single ? keys.slice(-1) : keys
              remember(next)
              setDraft(next)
            },
            actions: [],
            disabled: rowDisabled,
          }}
        />
      </Drawer>
    </>
  )
}
