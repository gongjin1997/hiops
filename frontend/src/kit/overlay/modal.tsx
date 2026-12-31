import * as DialogPrimitive from '@radix-ui/react-dialog'
import { X } from 'lucide-react'
import * as React from 'react'
import { Button, ButtonSizeContext } from '@/components/ui/button'
import { msg } from '@/i18n'
import { cn } from '@/lib/utils'
import { UnderHeading } from '../display/heading'

/*
 * 对话框和抽屉。两者都是同一套规则：标题在上，内容自己滚动，操作在底边、主操作在最右；
 * 打开后焦点进到第一个能填的字段，关闭后回到打开它的按钮；Esc 和遮罩可关，提交中不可关。
 */

const overlayClass =
  'fixed inset-0 z-50 bg-overlay data-[state=open]:animate-in data-[state=closed]:animate-out data-[state=closed]:fade-out-0 data-[state=open]:fade-in-0'
const closeClass =
  'absolute right-3 top-3 z-10 flex size-8 items-center justify-center rounded-md text-muted-foreground transition-colors hover:bg-fill hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring'

/** 能填的字段：输入框、多行文本、下拉、编辑器、已选中的单选项；按钮和开关不算，禁用和只读的跳过。 */
const FIELD =
  'input:not([type="hidden"]):not([type="file"]):not([aria-hidden="true"]):not(:disabled):not([readonly]), input[role="combobox"]:not(:disabled), textarea:not(:disabled):not([readonly]), [contenteditable="true"], [role="radio"][aria-checked="true"]:not(:disabled)'

function focusFirst(
  root: HTMLElement | null,
  body: HTMLElement | null,
  prefer?: HTMLElement | null,
) {
  if (body && body.contains(document.activeElement)) return
  const target = prefer ?? body?.querySelector<HTMLElement>(FIELD)
  if (target) target.focus({ preventScroll: true })
  else root?.focus({ preventScroll: true })
}

/** 关闭后焦点还给谁：打开前聚焦的元素；从菜单项打开的，菜单已经收起，还给打开菜单的按钮。 */
function openerOf(el: Element | null): HTMLElement | null {
  if (!(el instanceof HTMLElement) || el === document.body) return null
  const menu = el.closest('[role="menu"]')
  return (menu && document.getElementById(menu.getAttribute('aria-labelledby') ?? '')) || el
}

interface BaseProps {
  open: boolean
  title?: React.ReactNode
  /** 标题下面的一行说明 */
  description?: React.ReactNode
  /** 点遮罩、按 Esc、点右上角 × */
  onClose?: () => void
  /** 完全关上（动画结束）或完全打开以后 */
  onOpened?: () => void
  onClosed?: () => void
  /** 不让关：提交中 */
  locked?: boolean
  /** 点遮罩能不能关，默认能 */
  maskClosable?: boolean
  footer?: React.ReactNode
  children?: React.ReactNode
  bodyClassName?: string
  className?: string
  /** 打开时聚焦到它，默认聚焦到第一个能填的字段 */
  initialFocus?: React.RefObject<HTMLElement | null>
  'aria-label'?: string
  /** 挂到哪个元素里，默认 body；全屏显示的元素里要挂到它自己里面 */
  container?: HTMLElement | null
}

function useOverlay({ open, onOpened, onClosed, initialFocus }: BaseProps) {
  const panel = React.useRef<HTMLDivElement>(null)
  const body = React.useRef<HTMLDivElement>(null)
  const calls = React.useRef({ onOpened, onClosed })
  calls.current = { onOpened, onClosed }
  // 在渲染时记下：带 autoFocus 的输入框一挂载就会把焦点拿走，等到副作用里再记就晚了
  const opener = React.useRef<HTMLElement | null>(null)
  const seen = React.useRef(false)
  if (open && !seen.current) opener.current = openerOf(document.activeElement)
  seen.current = open
  const autoFocus = (e: Event) => {
    e.preventDefault()
    focusFirst(panel.current, body.current, initialFocus?.current)
    calls.current.onOpened?.()
  }
  const returnFocus = (e: Event) => {
    e.preventDefault()
    // 焦点已经去了别处（又开了一个对话框、跳到别的页面）就不抢
    if (!document.activeElement || document.activeElement === document.body) {
      const back = opener.current?.isConnected ? opener.current : document.getElementById('hi-main')
      back?.focus({ preventScroll: true })
    }
    // 还开着就被整块卸载的（换了页面）不算关闭
    if (!seen.current) calls.current.onClosed?.()
  }
  return { panel, body, autoFocus, returnFocus }
}

const guard = (locked: boolean | undefined, maskClosable = true) => ({
  onEscapeKeyDown: (e: Event) => {
    if (locked) e.preventDefault()
  },
  // 提示条、下拉这些浮层在对话框外面，点它们不算点遮罩
  onInteractOutside: (e: Event) => {
    const target = e.target as HTMLElement | null
    if (locked || !maskClosable || target?.closest?.('[data-sonner-toaster]')) e.preventDefault()
  },
})

export interface ModalProps extends BaseProps {
  /** 宽度（像素），窄屏时占满 */
  width?: number
  /** 默认页脚的按钮；自己写 footer 时不用 */
  okText?: React.ReactNode
  cancelText?: React.ReactNode
  onOk?: () => void
  danger?: boolean
  /** 主操作正在进行：只锁主按钮，仍可取消；取消不了的提交另外写 locked */
  busy?: boolean
  okDisabled?: boolean
  /** 不要标题栏、关闭按钮和内边距，内容自己排（搜索面板）；必须写 aria-label */
  bare?: boolean
}

export function Modal(props: ModalProps) {
  const {
    open,
    title,
    description,
    onClose,
    locked,
    maskClosable,
    footer,
    children,
    bodyClassName,
    className,
    width = 520,
    okText,
    cancelText,
    onOk,
    danger,
    busy,
    okDisabled,
    bare,
    ...rest
  } = props
  const { panel, body, autoFocus, returnFocus } = useOverlay(props)
  const foot =
    footer === undefined && onOk ? (
      <>
        <Button variant="outline" onClick={onClose} disabled={locked}>
          {cancelText ?? msg.common.cancel}
        </Button>
        <Button
          variant={danger ? 'destructive' : 'default'}
          loading={busy}
          disabled={okDisabled}
          onClick={onOk}
        >
          {okText ?? msg.common.ok}
        </Button>
      </>
    ) : (
      footer
    )
  return (
    <ButtonSizeContext.Provider value={undefined}>
      <DialogPrimitive.Root open={open} onOpenChange={(v) => !v && !locked && onClose?.()}>
        <DialogPrimitive.Portal container={props.container}>
          <DialogPrimitive.Overlay className={overlayClass} />
          <DialogPrimitive.Content
            ref={panel}
            aria-label={rest['aria-label']}
            tabIndex={-1}
            aria-describedby={undefined}
            onOpenAutoFocus={autoFocus}
            onCloseAutoFocus={returnFocus}
            {...guard(locked, maskClosable)}
            style={{ '--modal-width': `${width}px` } as React.CSSProperties}
            className={cn(
              'fixed inset-x-0 bottom-0 z-50 flex max-h-[92vh] w-full flex-col rounded-t-xl border bg-card shadow-sheet outline-none data-[state=open]:animate-in data-[state=closed]:animate-out data-[state=closed]:fade-out-0 data-[state=open]:fade-in-0 data-[state=open]:slide-in-from-bottom-4',
              'sm:inset-x-auto sm:bottom-auto sm:left-1/2 sm:top-[10vh] sm:max-h-[80vh] sm:w-[min(var(--modal-width),calc(100vw-48px))] sm:-translate-x-1/2 sm:rounded-xl sm:data-[state=closed]:zoom-out-[0.98] sm:data-[state=open]:zoom-in-[0.98] sm:data-[state=open]:slide-in-from-bottom-0',
              className,
            )}
          >
            <div className={bare ? 'sr-only' : 'shrink-0 px-6 pb-3 pr-14 pt-5 max-md:pl-4'}>
              <DialogPrimitive.Title asChild>
                <h2 className="text-base font-semibold leading-6">{title ?? rest['aria-label']}</h2>
              </DialogPrimitive.Title>
              {description && (
                <div className="mt-1 text-13 text-muted-foreground">{description}</div>
              )}
            </div>
            <div
              ref={body}
              className={cn(
                bare
                  ? 'flex min-h-0 flex-1 flex-col overflow-hidden'
                  : 'min-h-0 flex-1 overflow-y-auto px-6 pb-2 pt-1 max-md:px-4',
                !bare && !foot && 'pb-6',
                bodyClassName,
              )}
            >
              <UnderHeading>{children}</UnderHeading>
            </div>
            {foot && (
              <div className="flex shrink-0 flex-wrap items-center justify-end gap-2 px-6 pb-5 pt-4 max-md:px-4">
                {foot}
              </div>
            )}
            {!locked && !bare && onClose && (
              <DialogPrimitive.Close className={closeClass} aria-label={msg.common.closeWindow}>
                <X className="size-4" aria-hidden />
              </DialogPrimitive.Close>
            )}
          </DialogPrimitive.Content>
        </DialogPrimitive.Portal>
      </DialogPrimitive.Root>
    </ButtonSizeContext.Provider>
  )
}

export interface DrawerProps extends BaseProps {
  /** 宽度（像素）或 'full'（占满视口，放大编辑） */
  size?: number | 'full'
  /** bottom：手机上从底部升起的面板 */
  side?: 'right' | 'left' | 'bottom'
  /** 内容自己铺满、自己滚动（整张表、列表），抽屉不留边 */
  flush?: boolean
}

export function Drawer(props: DrawerProps) {
  const {
    open,
    title,
    description,
    onClose,
    locked,
    maskClosable,
    footer,
    children,
    bodyClassName,
    className,
    size = 480,
    side = 'right',
    flush,
    ...rest
  } = props
  const { panel, body, autoFocus, returnFocus } = useOverlay(props)
  return (
    <ButtonSizeContext.Provider value={undefined}>
      <DialogPrimitive.Root open={open} onOpenChange={(v) => !v && !locked && onClose?.()}>
        <DialogPrimitive.Portal container={props.container}>
          <DialogPrimitive.Overlay className={overlayClass} />
          <DialogPrimitive.Content
            ref={panel}
            aria-label={rest['aria-label']}
            data-drawer=""
            tabIndex={-1}
            aria-describedby={undefined}
            onOpenAutoFocus={autoFocus}
            onCloseAutoFocus={returnFocus}
            {...guard(locked, maskClosable)}
            style={
              side === 'bottom'
                ? undefined
                : { width: size === 'full' ? '100%' : `min(${size}px, 100vw)` }
            }
            className={cn(
              'fixed z-50 flex flex-col bg-card shadow-sheet outline-none duration-200 data-[state=open]:animate-in data-[state=closed]:animate-out',
              side === 'right' &&
                'inset-y-0 right-0 border-l data-[state=closed]:slide-out-to-right data-[state=open]:slide-in-from-right',
              side === 'left' &&
                'inset-y-0 left-0 border-r data-[state=closed]:slide-out-to-left data-[state=open]:slide-in-from-left',
              side === 'bottom' &&
                'inset-x-0 bottom-0 max-h-[85vh] rounded-t-xl border-t data-[state=closed]:slide-out-to-bottom data-[state=open]:slide-in-from-bottom',
              className,
            )}
          >
            <div className="flex min-h-14 shrink-0 items-center gap-3 border-b px-6 py-3 pr-14 max-md:pl-4">
              <div className="min-w-0 flex-1">
                <DialogPrimitive.Title asChild>
                  <h2 className="truncate text-base font-semibold leading-6">
                    {title ?? rest['aria-label']}
                  </h2>
                </DialogPrimitive.Title>
                {description && <div className="text-13 text-muted-foreground">{description}</div>}
              </div>
            </div>
            <div
              ref={body}
              className={cn(
                'min-h-0 flex-1',
                flush ? 'flex flex-col overflow-hidden' : 'overflow-y-auto px-6 py-5 max-md:px-4',
                bodyClassName,
              )}
            >
              <UnderHeading>{children}</UnderHeading>
            </div>
            {footer && (
              <div className="flex shrink-0 flex-wrap items-center justify-end gap-2 border-t px-6 py-3 max-md:px-4">
                {footer}
              </div>
            )}
            {!locked && onClose && (
              <DialogPrimitive.Close className={closeClass} aria-label={msg.common.closeWindow}>
                <X className="size-4" aria-hidden />
              </DialogPrimitive.Close>
            )}
          </DialogPrimitive.Content>
        </DialogPrimitive.Portal>
      </DialogPrimitive.Root>
    </ButtonSizeContext.Provider>
  )
}
