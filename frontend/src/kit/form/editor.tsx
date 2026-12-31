import * as React from 'react'
import { useQueryClient, type QueryKey } from '@tanstack/react-query'
import { msg } from '@/i18n'
import { useAction } from '@/lib/query/action'
import { isApiError, type FieldNameMapper } from '@/lib/request/errors'
import { errorContent } from '../feedback/request-error'
import type { ToastContent } from '../feedback/toast'
import { FormDrawer, FormModal } from './containers'
import { useDraftChanges } from './navigation'
import { Form, type FormInstance } from './form'

/** 服务端说的字段在表单里有的，已经标在输入框下面；这里只留表单里找不到位置的那些。 */
function rest<V>(form: FormInstance<V>, error: unknown): React.ReactNode {
  if (!error) return undefined
  const fields = isApiError(error) ? error.fieldErrors : []
  if (!fields.length) return errorContent(error)
  const shown = new Set(form.getFieldsError().flatMap((f) => f.errors as React.ReactNode[]))
  const hidden = [...new Set(fields.map((f) => f.message))].filter((text) => !shown.has(text))
  return hidden.length ? hidden.join(msg.common.itemSep) : undefined
}

export interface FormEditorProps<V extends object, R> {
  /** drawer：6 个字段以上，或者带表格、编辑器；modal：不超过 5 个字段 */
  as?: 'drawer' | 'modal'
  title: React.ReactNode
  size?: 480 | 720 | 960
  form: FormInstance<V>
  initial: Partial<V>
  save: (values: V) => Promise<R>
  submitText?: React.ReactNode
  /** 保存成功的提示；结果直接出现在页面上时不用写 */
  saved?: string | ((result: R, values: V) => ToastContent)
  /** 保存成功、或者别人先改了时，要重新读的查询 */
  invalidate?: readonly QueryKey[]
  /** 服务端字段名和表单字段名不一样时的对照 */
  fieldMap?: FieldNameMapper
  onSaved?: (result: R, values: V) => void
  onClose: () => void
  children: React.ReactNode
}

/**
 * 新建、编辑一条记录：放在抽屉或对话框里的表单。
 * 保存、标字段错误、没保存就离开时的确认、成功提示和刷新都在这里，页面只写字段。
 */
export function FormEditor<V extends object, R = unknown>({
  as = 'drawer',
  title,
  size = 480,
  form,
  initial,
  save,
  submitText,
  saved,
  invalidate,
  fieldMap,
  onSaved,
  onClose,
  children,
}: FormEditorProps<V, R>) {
  const client = useQueryClient()
  const { dirty, markDirty } = useDraftChanges()
  const [open, setOpen] = React.useState(true)
  const close = () => {
    // 路由后退可能晚于请求结束。先关闭本层，避免重新登记已保存或已放弃的草稿。
    setOpen(false)
    onClose()
  }
  const reread = () => {
    for (const queryKey of invalidate ?? []) void client.invalidateQueries({ queryKey })
  }
  const write = async (values: V) => {
    try {
      return await save(values)
    } catch (error) {
      // 别人先改了：表单里的内容留着，背后的页面换成最新的
      if (isApiError(error) && error.status === 409) reread()
      throw error
    }
  }
  const action = useAction<V, R, V>(write, {
    form,
    fieldMap,
    success: saved,
    errorToast: false,
    onSuccess: (result, values) => {
      reread()
      onSaved?.(result, values)
      close()
    },
  })
  const props = {
    open,
    title,
    submitText,
    submitting: action.isPending,
    dirty,
    onClose: close,
    onSubmit: () => !action.isPending && form.submit(),
    error: rest(form, action.error),
    children: (
      <Form
        form={form}
        initialValues={initial as never}
        disabled={action.isPending}
        scrollToFirstError={{ focus: true, block: 'nearest' }}
        onValuesChange={() => {
          markDirty()
          if (action.isError) action.reset()
        }}
        onFinish={(values) => action.mutate(values as V)}
      >
        {children}
        {/* 保存按钮在表单外面；放一个看不见的，在输入框里按回车就能提交 */}
        <button type="submit" hidden disabled={action.isPending} />
      </Form>
    ),
  }
  return as === 'modal' ? <FormModal {...props} /> : <FormDrawer size={size} {...props} />
}
