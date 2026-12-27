// 列表页接导入、导出只写一个 useSheet：给出工具栏按钮、批量操作和对话框。
import { type ReactNode, useState } from 'react'
import { msg } from '@/i18n'
import { type ActionDef, type BatchAction, toast } from '@/kit'
import { useAction } from '@/lib/query/action'
import { ImportDialog } from './ImportDialog'
import { exportSheet, type SheetSource } from './sheet'

const T = msg.sheet

export function useSheet({
  env,
  source,
  unit,
  canImport,
  onDone,
}: {
  env: string
  source: SheetSource
  /** 计数单位：台、个 */
  unit: string
  canImport: boolean
  onDone: () => void
}): {
  /** “更多”菜单里的导入、导出。ids 是当前筛选出来的，全部时不传 */
  menu: (ids?: string[]) => ActionDef[]
  /** 勾选以后的“导出所选” */
  batch: (ids: string[]) => BatchAction
  open: () => void
  dialog: ReactNode
} {
  const [importing, setImporting] = useState(false)
  const save = useAction(async (ids?: string[]) => {
    if (ids && !ids.length) {
      void toast.warning(T.exportEmpty)
      return
    }
    await exportSheet(env, source, ids)
    if (ids) void toast.success(T.exported(ids.length, unit))
  })
  const open = () => setImporting(true)
  return {
    menu: (ids) => [
      ...(canImport ? [{ key: 'import', label: msg.common.import, onClick: open }] : []),
      { key: 'export', label: T.exportAll, onClick: () => save.mutate(ids) },
    ],
    batch: (ids) => ({ key: 'export', label: T.exportPicked, onClick: () => save.mutate(ids) }),
    open,
    dialog: canImport && importing && (
      <ImportDialog env={env} source={source} onClose={() => setImporting(false)} onDone={onDone} />
    ),
  }
}
