import * as React from 'react'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { msg } from '@/i18n'
import { errorText } from '@/lib/query/action'
import { StatusTag } from '../display/status'
import { Modal } from '../overlay/modal'
import { Notice } from './notice'

export interface ConfirmOptions {
  title: React.ReactNode
  /** 后果：会影响什么、能不能恢复 */
  content?: React.ReactNode
  /** 按钮写动作本身，如“删除”“停用” */
  okText: React.ReactNode
  cancelText?: React.ReactNode
  /** 删除、停用等不可逆的操作：红色按钮 */
  danger?: boolean
  /** 有风险但可恢复 */
  warning?: boolean
  /** 要输入这段文字才能确认（对象名称、环境名称） */
  typeToConfirm?: string
  typeKind?: 'object' | 'environment'
  /** 目标在生产环境：标题上方显示标签 */
  productionLabel?: string
  width?: number
  /** 对象或筛选范围失效时撤下确认，不再接受旧对话框的回调。 */
  signal?: AbortSignal
  /** 点确定后执行；失败时错误留在对话框里，可以改正后重试 */
  onOk?: () => Promise<unknown> | unknown
}

type Pending = ConfirmOptions & { resolve: (ok: boolean) => void }

const Ctx = React.createContext<(o: ConfirmOptions) => Promise<boolean>>(() =>
  Promise.resolve(false),
)

/** 全站的确认框，挂在应用最外层；页面用 useConfirm() 调用，返回是否确认。 */
export function ConfirmProvider({ children }: { children: React.ReactNode }) {
  const [pending, setPending] = React.useState<Pending | null>(null)
  // 关闭动画期间继续显示刚才的内容，不闪成空白
  const last = React.useRef<Pending | null>(null)
  if (pending) last.current = pending
  const [typed, setTyped] = React.useState('')
  const [busy, setBusy] = React.useState(false)
  const [error, setError] = React.useState('')
  const input = React.useRef<HTMLInputElement>(null)
  const cancel = React.useRef<HTMLButtonElement>(null)

  const active = React.useRef<Pending | null>(null)
  const finish = React.useCallback((target: Pending, accepted: boolean) => {
    if (active.current !== target) return
    active.current = null
    setPending(null)
    setBusy(false)
    target.resolve(accepted)
  }, [])
  const open = React.useCallback(
    (options: ConfirmOptions) =>
      new Promise<boolean>((resolve) => {
        if (options.signal?.aborted) return resolve(false)
        active.current?.resolve(false)
        const next = { ...options, resolve }
        active.current = next
        setTyped('')
        setError('')
        setBusy(false)
        setPending(next)
      }),
    [],
  )
  React.useLayoutEffect(() => {
    if (!pending?.signal) return
    const signal = pending.signal
    const abort = () => finish(pending, false)
    if (signal.aborted) abort()
    else signal.addEventListener('abort', abort)
    return () => signal.removeEventListener('abort', abort)
  }, [finish, pending])
  React.useLayoutEffect(
    () => () => {
      active.current?.resolve(false)
      active.current = null
    },
    [],
  )
  const close = () => {
    if (pending && !busy) finish(pending, false)
  }
  const p = pending ?? last.current
  const blocked = !!p?.typeToConfirm && typed !== p.typeToConfirm
  const run = async () => {
    if (!pending || pending !== active.current || pending.signal?.aborted || blocked || busy) return
    if (pending.onOk) {
      setBusy(true)
      setError('')
      try {
        await pending.onOk()
      } catch (e) {
        if (active.current !== pending) return
        setBusy(false)
        setError(errorText(e))
        return
      }
    }
    finish(pending, true)
  }

  return (
    <Ctx.Provider value={open}>
      {children}
      <Modal
        open={!!pending}
        width={p?.width ?? 440}
        locked={busy}
        onClose={close}
        initialFocus={p?.typeToConfirm ? input : cancel}
        title={
          <span className="flex flex-col items-start gap-2">
            {p?.productionLabel && (
              <StatusTag tone="error" icon={false}>
                {p.productionLabel}
              </StatusTag>
            )}
            {p?.title}
          </span>
        }
        footer={
          p && (
            <ConfirmButtons
              cancelRef={cancel}
              options={p}
              busy={busy}
              blocked={blocked}
              onCancel={close}
              onOk={() => void run()}
            />
          )
        }
      >
        {p && (
          <div className="flex flex-col gap-4 text-sm text-muted-foreground">
            {p.content && <div className="break-words">{p.content}</div>}
            {p.typeToConfirm && (
              <div className="text-foreground">
                <label htmlFor="type-to-confirm" className="mb-1.5 block text-13">
                  {p.typeKind === 'environment'
                    ? msg.common.typeEnvToConfirmBefore
                    : msg.common.typeToConfirmBefore}{' '}
                  <b className="font-semibold">{p.typeToConfirm}</b> {msg.common.typeToConfirmAfter}
                </label>
                <Input
                  ref={input}
                  id="type-to-confirm"
                  value={typed}
                  autoComplete="off"
                  spellCheck={false}
                  onChange={(e) => setTyped(e.target.value)}
                  onEnter={() => void run()}
                />
              </div>
            )}
            {error && <Notice type="error">{error}</Notice>}
          </div>
        )}
      </Modal>
    </Ctx.Provider>
  )
}

export const useConfirm = () => React.useContext(Ctx)

function ConfirmButtons({
  options: o,
  busy,
  blocked,
  onCancel,
  onOk,
  cancelRef,
}: {
  options: ConfirmOptions
  busy: boolean
  blocked: boolean
  onCancel: () => void
  onOk: () => void
  cancelRef: React.Ref<HTMLButtonElement>
}) {
  return (
    <>
      <Button ref={cancelRef} variant="outline" onClick={onCancel} disabled={busy}>
        {o.cancelText ?? msg.common.cancel}
      </Button>
      <Button
        variant={o.danger ? 'destructive' : 'default'}
        loading={busy}
        disabled={blocked}
        onClick={onOk}
      >
        {o.okText}
      </Button>
    </>
  )
}
