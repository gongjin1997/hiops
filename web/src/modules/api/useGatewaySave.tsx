import { useId, useLayoutEffect, useRef, useState } from 'react'

import { useAction, type ActionOptions } from '@/lib/query/action'
import { gatewayErrors } from './gatewayFields'
import { type ConfirmOptions, type FormInstance, Notice, useConfirm } from '@/kit'

type Options<V, R> = Pick<ActionOptions<V, R>, 'invalidate'> & {
  success: string
  onClose?: () => void
  lockedAlias?: boolean
  confirm?: Pick<ConfirmOptions, 'title' | 'content' | 'okText'>
}

function changedPath(changed: unknown, path: (string | number)[]): boolean {
  if (path.length === 0) return true
  const [key, ...rest] = path
  return (
    !!changed &&
    typeof changed === 'object' &&
    Object.hasOwn(changed, key) &&
    changedPath((changed as Record<string, unknown>)[key], rest)
  )
}

export function useGatewaySave<V extends object, R>(
  form: FormInstance<V>,
  write: (values: V) => Promise<R>,
  options: Options<V, R>,
) {
  const id = useId()
  const confirm = useConfirm()
  const active = useRef(false)
  const pending = useRef(false)
  const [dirty, setDirty] = useState(false)
  const [failure, setFailure] = useState<ReturnType<typeof gatewayErrors>>()
  const [submitting, setSubmitting] = useState(false)
  const confirming = useRef<Element | null>(null)
  const alert = useRef<HTMLSpanElement>(null)
  const mutation = useAction(write, {
    success: () => (active.current ? options.success : ''),
    invalidate: options.invalidate,
    errorToast: false,
  })

  useLayoutEffect(() => {
    active.current = true
    return () => {
      active.current = false
    }
  }, [])

  // 等待控件恢复可用，再按页面顺序定位，避免响应乱序或删行后聚焦别的表单。
  useLayoutEffect(() => {
    if (submitting || !failure) return
    let frame: number
    function locate() {
      // L2 确认框退场时会恢复触发按钮的焦点，等它退出再聚焦字段。
      if (confirming.current?.getClientRects().length) {
        frame = requestAnimationFrame(locate)
        return
      }
      confirming.current = null
      const first =
        document
          .getElementById(id)
          ?.querySelector<HTMLElement>(
            'input[aria-invalid="true"]:not(:disabled), textarea[aria-invalid="true"]:not(:disabled), button[aria-invalid="true"]:not(:disabled)',
          ) ?? alert.current
      first?.scrollIntoView?.({ block: 'center' })
      first?.focus({ preventScroll: true })
    }
    frame = requestAnimationFrame(locate)
    return () => cancelAnimationFrame(frame)
  }, [id, submitting, failure])

  const clearFields = (changed?: Partial<V>) => {
    const fields = form
      .getFieldsError()
      .filter(({ name, errors }) => errors.length && (!changed || changedPath(changed, name)))
    if (fields.length) {
      const reset = fields.map(({ name }) => ({ name, errors: [] as string[] }))
      form.setFields(reset as Parameters<typeof form.setFields>[0])
    }
    setFailure(undefined)
  }

  const onFinish = async (values: V) => {
    if (!active.current || pending.current) return
    pending.current = true
    try {
      // 确认框只负责确认，失败回到抽屉。切换环境或对象后，旧确认不能提交。
      if (options.confirm) {
        const accepted = await confirm({
          ...options.confirm,
          content: (
            <span
              ref={(node) => {
                if (node) confirming.current = node.closest('[role="dialog"]')
              }}
            >
              {options.confirm.content}
            </span>
          ),
        })
        if (!accepted || !active.current) return
      }
      clearFields()
      setSubmitting(true)
      await mutation.mutateAsync(values)
      if (!active.current) return
      setDirty(false)
      options.onClose?.()
    } catch (error) {
      if (!active.current) return
      const result = gatewayErrors(form as FormInstance, error, values, options.lockedAlias)
      form.setFields(result.fields as Parameters<typeof form.setFields>[0])
      setFailure(result)
    } finally {
      pending.current = false
      if (active.current) setSubmitting(false)
    }
  }

  const error = failure?.notice && (
    <Notice type="error">
      <span className="block rounded-sm [overflow-wrap:anywhere]" tabIndex={-1} ref={alert}>
        {failure.notice}
      </span>
    </Notice>
  )

  return {
    dirty,
    submitting,
    error,
    drawerProps: {
      dirty,
      submitting,
      onSubmit: () => form.submit(),
      onClose: () => {
        if (!pending.current && active.current) options.onClose?.()
      },
      extraFooter: error && <div className="min-w-0 flex-[0_0_100%]">{error}</div>,
    },
    formProps: {
      form,
      id,
      onFinish,
      disabled: submitting,
      scrollToFirstError: { focus: true },
      onValuesChange: (changed: Partial<V>) => {
        setDirty(true)
        clearFields(changed)
      },
    },
  }
}
