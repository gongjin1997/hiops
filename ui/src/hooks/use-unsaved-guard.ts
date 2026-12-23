import { useBlocker } from '@tanstack/react-router'
import { confirm } from '@/components/common/confirm'

/**
 * 有没保存的修改时，离开页面（点菜单、后退、关标签页）先问一句。
 *   useUnsavedGuard(form.formState.isDirty && !saved)
 */
export function useUnsavedGuard(dirty: boolean, description = '修改还没有保存，离开后会丢失。') {
  useBlocker({
    shouldBlockFn: async () => {
      if (!dirty) return false
      return !(await confirm({ title: '离开这个页面？', description, confirmText: '离开' }))
    },
    enableBeforeUnload: () => dirty,
  })
}
