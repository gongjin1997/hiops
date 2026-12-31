// 写操作（DESIGN.md「提示与反馈」）：成功给浮层提示并刷新相关列表；失败时表单里的错误显示在表单底部，行内操作的错误用浮层提示。
import { useEffect, useId, useRef, useState } from 'react'
import { useMutation, useQueryClient, type QueryKey } from '@tanstack/react-query'
import { applyFormFieldErrors, isApiError, type FieldNameMapper } from '@/lib/request/errors'
import { msg } from '@/i18n'
// 不从 @/kit 总入口引：底座里的表单和确认框也用这个文件，绕回总入口会让分包成环
import { internalError } from '@/kit/feedback/request-error'
import { toast, type ToastContent } from '@/kit/feedback/toast'
import type { FormInstance } from '@/kit/form/form'

export interface ActionOptions<V, R, F = unknown> {
  /** 成功提示；不给则不提示 */
  success?: string | ((result: R, vars: V) => ToastContent)
  /** 成功后失效的查询键（前缀匹配）；写成数组的，别人先改了（409）时也重新读 */
  invalidate?: readonly QueryKey[] | ((result: R, vars: V) => readonly QueryKey[])
  /** 同步类写操作可能已部分完成，失败时也刷新固定的查询键。 */
  refreshOnError?: boolean
  onSuccess?: (result: R, vars: V) => void
  /** 可选：表单实例。收到后端 422/400 details.fields 时自动标到对应输入框下并滚动聚焦首个出错字段（G05）。 */
  form?: FormInstance<F>
  /** 可选：后端字段路径到表单 Form.Item name 的映射（G05）。 */
  fieldMap?: FieldNameMapper
  /** 失败时是否弹浮层提示。表单把错误显示在自己的底部，传 false */
  errorToast?: boolean
}

interface PendingFieldFocus {
  seq: number
  firstField: (string | number)[]
  fields: (string | number)[][]
}

export function useAction<V = void, R = unknown, F = unknown>(
  fn: (vars: V) => Promise<R>,
  opts: ActionOptions<V, R, F> = {},
) {
  const qc = useQueryClient()
  const errorKey = useId()
  const formRef = useRef(opts.form)
  formRef.current = opts.form
  const focusSeq = useRef(0)
  const handledSeq = useRef(0)
  const [pendingFocus, setPendingFocus] = useState<PendingFieldFocus | null>(null)

  const mutation = useMutation<R, unknown, V>({
    mutationFn: fn,
    onMutate: () => {
      setPendingFocus(null)
    },
    onSuccess: async (result, vars) => {
      const keys =
        typeof opts.invalidate === 'function'
          ? opts.invalidate(result, vars)
          : (opts.invalidate ?? [])
      await Promise.all(keys.map((queryKey) => qc.invalidateQueries({ queryKey })))
      const text = typeof opts.success === 'function' ? opts.success(result, vars) : opts.success
      if (text) void toast.success(text)
      opts.onSuccess?.(result, vars)
    },
    onError: (e) => {
      if (
        typeof opts.invalidate !== 'function' &&
        (opts.refreshOnError || (isApiError(e) && e.status === 409))
      )
        for (const queryKey of opts.invalidate ?? []) void qc.invalidateQueries({ queryKey })
      const failure = internalError(e)
      if (opts.form && !failure) {
        const res = applyFormFieldErrors(
          (fields) => opts.form!.setFields(fields as Parameters<FormInstance<F>['setFields']>[0]),
          e,
          { fieldMap: opts.fieldMap },
        )
        if (res.firstField && typeof opts.form.scrollToField === 'function') {
          focusSeq.current += 1
          setPendingFocus({ seq: focusSeq.current, firstField: res.firstField, fields: res.fields })
        }
      }
      if (opts.errorToast === false) return
      const content = failure?.content ?? failure?.text ?? errorText(e)
      void toast.error({ key: errorKey, content, duration: failure?.content ? 8 : 5 })
    },
  })

  // 表单在提交期间常通过 disabled={isPending} 禁用控件；等 React 恢复可编辑后再滚动并聚焦，避免浏览器静默丢弃禁用控件的 focus。
  useEffect(() => {
    if (!pendingFocus || mutation.isPending || handledSeq.current === pendingFocus.seq) return
    handledSeq.current = pendingFocus.seq
    const form = formRef.current
    if (form && typeof form.scrollToField === 'function') {
      const target =
        typeof form.getFieldInstance === 'function'
          ? (pendingFocus.fields.find((name) => form.getFieldInstance(name as never) != null) ??
            pendingFocus.firstField)
          : pendingFocus.firstField
      try {
        form.scrollToField(target as Parameters<FormInstance<F>['scrollToField']>[0], {
          focus: true,
          block: 'center',
        })
      } catch {
        // 忽略无布局测试环境或字段尚未挂载时的滚动异常，保留字段错误绑定。
      }
    }
    setPendingFocus(null)
  }, [pendingFocus, mutation.isPending])

  return mutation
}

/** 表单继续接收字符串。内部错误只使用校验过的请求编号。 */
export function errorText(e: unknown): string {
  const failure = internalError(e)
  if (failure) return failure.text
  if (isApiError(e) || e instanceof Error) return e.message
  return msg.common.errors.operationFailed(0)
}
