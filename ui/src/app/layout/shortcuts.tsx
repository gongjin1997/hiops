import * as React from 'react'
import { create } from 'zustand'
import {
  Dialog,
  DialogBody,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Kbd } from '@/components/ui/misc'
import { usePreferences } from '@/stores/preferences'

const useShortcutsStore = create<{ open: boolean; set: (o: boolean) => void }>((set) => ({
  open: false,
  set: (open) => set({ open }),
}))

export const openShortcuts = () => useShortcutsStore.getState().set(true)

const isMac = typeof navigator !== 'undefined' && /Mac|iPhone|iPad/.test(navigator.platform)
const mod = isMac ? '⌘' : 'Ctrl'

const groups: Array<{ title: string; items: Array<{ keys: string[]; label: string }> }> = [
  {
    title: '全局',
    items: [
      { keys: [mod, 'K'], label: '搜安装、机器、页面' },
      { keys: ['/'], label: '聚焦当前页的搜索框' },
      { keys: ['['], label: '收起或展开侧栏' },
      { keys: ['?'], label: '打开这张快捷键表' },
      { keys: ['Esc'], label: '关闭弹窗、抽屉和菜单' },
    ],
  },
  {
    title: '列表和表单',
    items: [
      { keys: ['Enter'], label: '在搜索框或查询表单里立即查询' },
      { keys: ['↑', '↓'], label: '数字输入框加减，按住 Shift 一次 10' },
    ],
  },
  {
    title: '日志',
    items: [
      { keys: [mod, 'F'], label: '日志内搜索（焦点在日志里时）' },
      { keys: ['Enter'], label: '搜索时跳到下一处，Shift + Enter 上一处' },
    ],
  },
]

/** 正在输入时不响应单键快捷键 */
function typing(e: KeyboardEvent) {
  const t = e.target as HTMLElement | null
  if (!t) return false
  return (
    t.isContentEditable ||
    ['INPUT', 'TEXTAREA', 'SELECT'].includes(t.tagName) ||
    !!t.closest('.xterm, [role="dialog"], [role="menu"], [role="listbox"]')
  )
}

/** 全局单键快捷键 + 快捷键说明弹窗，放在主布局里一次 */
export function Shortcuts() {
  const { open, set } = useShortcutsStore()
  const toggleSidebar = usePreferences((s) => s.toggleSidebar)

  React.useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.metaKey || e.ctrlKey || e.altKey || typing(e)) return
      if (e.key === '?') {
        e.preventDefault()
        set(true)
      } else if (e.key === '/') {
        const input = document.querySelector<HTMLInputElement>('input[data-page-search]')
        if (input) {
          e.preventDefault()
          input.focus()
          input.select()
        }
      } else if (e.key === '[') {
        e.preventDefault()
        toggleSidebar()
      }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [set, toggleSidebar])

  return (
    <Dialog open={open} onOpenChange={set}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>快捷键</DialogTitle>
          <DialogDescription>正在输入时，单个按键的快捷键不会触发。</DialogDescription>
        </DialogHeader>
        <DialogBody className="space-y-5 pb-5">
          {groups.map((g) => (
            <section key={g.title}>
              <h3 className="mb-1.5 text-xs font-medium text-muted-foreground">{g.title}</h3>
              <ul className="divide-y">
                {g.items.map((i) => (
                  <li
                    key={i.label}
                    className="flex items-center justify-between gap-4 py-2 text-sm"
                  >
                    <span>{i.label}</span>
                    <span className="flex shrink-0 items-center gap-1">
                      {i.keys.map((k) => (
                        <Kbd key={k}>{k}</Kbd>
                      ))}
                    </span>
                  </li>
                ))}
              </ul>
            </section>
          ))}
        </DialogBody>
      </DialogContent>
    </Dialog>
  )
}
