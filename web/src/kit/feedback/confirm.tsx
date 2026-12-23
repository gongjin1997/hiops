import * as React from 'react'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { msg } from '@/i18n'
import { normalizeEnvClass, useCurrentEnvironment } from '@/lib/env'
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

  const open = React.useCallback(
    (o: ConfirmOptions) =>
      new Promise<boolean>((resolve) => {
        setTyped('')
        setError('')
        setBusy(false)
        setPending({ ...o, resolve })
      }),
    [],
  )
  const close = (ok: boolean) => {
    if (busy) return
    pending?.resolve(ok)
    setPending(null)
  }
  const p = pending ?? last.current
  const blocked = !!p?.typeToConfirm && typed !== p.typeToConfirm
  const run = async () => {
    if (!pending || blocked || busy) return
    if (pending.onOk) {
      setBusy(true)
      setError('')
      try {
        await pending.onOk()
      } catch (e) {
        setBusy(false)
        setError(errorText(e))
        return
      }
      setBusy(false)
    }
    pending.resolve(true)
    setPending(null)
  }

  return (
    <Ctx.Provider value={open}>
      {children}
      <Modal
        open={!!pending}
        width={p?.width ?? 440}
        locked={busy}
        onClose={() => close(false)}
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
              onCancel={() => close(false)}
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

export interface ExecConfirmOptions {
  title: React.ReactNode
  /** 一句话写明目标和数量，如“将在 华东生产 的 6 台主机上执行 start-service.sh” */
  content?: React.ReactNode
  okText: React.ReactNode
  danger?: boolean
  /** 非生产环境要不要确认，默认要 */
  level?: 'none' | 'confirm'
  /** 执行；生产环境传入环境名称，其余传 undefined（不要把字段放进请求体） */
  run: (confirmEnvironment: string | undefined) => Promise<unknown>
}

/** 执行类动作的确认：生产环境必须输入环境名称，其余环境按 level 决定。返回是否执行了。 */
export function useExecConfirm() {
  const confirm = useConfirm()
  const { env } = useCurrentEnvironment()
  return React.useCallback(
    async (o: ExecConfirmOptions): Promise<boolean> => {
      const production = !!env && normalizeEnvClass(env.class) === 'production'
      if (!production && o.level === 'none') {
        await o.run(undefined)
        return true
      }
      return confirm({
        title: o.title,
        content: o.content,
        okText: o.okText,
        danger: o.danger,
        warning: production && !o.danger,
        typeToConfirm: production ? env.name : undefined,
        typeKind: production ? 'environment' : undefined,
        productionLabel: production ? msg.common.productionTarget(env.name) : undefined,
        onOk: () => o.run(production ? env.name : undefined),
      })
    },
    [confirm, env],
  )
}
