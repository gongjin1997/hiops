import * as React from 'react'
import { create } from 'zustand'
import {
  AlertDialog,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from '@/components/ui/alert-dialog'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'

export interface ConfirmOptions {
  title: React.ReactNode
  description?: React.ReactNode
  confirmText?: string
  cancelText?: string
  /** 危险操作：确认按钮变红 */
  danger?: boolean
  /** 要求输入这段文字才能确认（例如删除生产资源时输入名称） */
  typeToConfirm?: string
  /** 确认时执行的异步操作，执行期间按钮显示加载，抛错则不关闭 */
  onConfirm?: () => unknown | Promise<unknown>
}

interface ConfirmState {
  options: ConfirmOptions | null
  resolve: ((ok: boolean) => void) | null
  busy: boolean
  typed: string
  open: (o: ConfirmOptions) => Promise<boolean>
  close: (ok: boolean) => void
}

const useConfirmStore = create<ConfirmState>((set, get) => ({
  options: null,
  resolve: null,
  busy: false,
  typed: '',
  open: (options) =>
    new Promise<boolean>((resolve) => {
      get().resolve?.(false)
      set({ options, resolve, busy: false, typed: '' })
    }),
  close: (ok) => {
    get().resolve?.(ok)
    set({ resolve: null, options: null, busy: false })
  },
}))

/**
 * 命令式确认框，不用在每个页面声明弹窗状态：
 *   if (await confirm({ title: '删除这台主机？', danger: true })) { ... }
 * 或者把操作交给它，自动处理加载和失败：
 *   confirm({ title: '删除？', danger: true, onConfirm: () => remove.mutateAsync(id) })
 */
export function confirm(options: ConfirmOptions) {
  return useConfirmStore.getState().open(options)
}

/** 放在应用根部一次 */
export function ConfirmHost() {
  const { options, close, busy, typed } = useConfirmStore()
  const setBusy = (b: boolean) => useConfirmStore.setState({ busy: b })
  const setTyped = (t: string) => useConfirmStore.setState({ typed: t })

  const blocked = !!options?.typeToConfirm && typed.trim() !== options.typeToConfirm

  const ok = async () => {
    if (!options || blocked) return
    if (options.onConfirm) {
      setBusy(true)
      try {
        await options.onConfirm()
      } catch {
        setBusy(false)
        return
      }
    }
    close(true)
  }

  return (
    <AlertDialog open={!!options} onOpenChange={(o) => !o && !busy && close(false)}>
      <AlertDialogContent>
        <AlertDialogHeader>
          <AlertDialogTitle>{options?.title}</AlertDialogTitle>
          {options?.description ? (
            <AlertDialogDescription>{options.description}</AlertDialogDescription>
          ) : (
            <AlertDialogDescription className="sr-only">确认操作</AlertDialogDescription>
          )}
        </AlertDialogHeader>
        {options?.typeToConfirm && (
          <div className="space-y-2">
            <p className="text-sm text-muted-foreground">
              请输入 <span className="font-medium text-foreground">{options.typeToConfirm}</span>{' '}
              以确认
            </p>
            <Input
              value={typed}
              onChange={(e) => setTyped(e.target.value)}
              autoFocus
              onKeyDown={(e) => e.key === 'Enter' && ok()}
            />
          </div>
        )}
        <AlertDialogFooter>
          <Button variant="outline" disabled={busy} onClick={() => close(false)}>
            {options?.cancelText ?? '取消'}
          </Button>
          <Button
            variant={options?.danger ? 'destructive' : 'default'}
            loading={busy}
            disabled={blocked}
            onClick={ok}
          >
            {options?.confirmText ?? (options?.danger ? '删除' : '确定')}
          </Button>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  )
}
