import { zodResolver } from '@hookform/resolvers/zod'
import * as React from 'react'
import {
  useForm,
  type DefaultValues,
  type FieldValues,
  type Path,
  type UseFormReturn,
} from 'react-hook-form'
import type { z } from 'zod'
import { Alert } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogBody,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Form, showFirstError } from '@/components/ui/form'
import { errorMessage, isApiError } from '@/lib/http'

/** 平台说得出是哪一项不对，而且表单里有这一项，就标在它上面。返回标上了没有 */
export function markField<T extends FieldValues>(form: UseFormReturn<T>, e: unknown): boolean {
  if (!isApiError(e) || !e.field) return false
  if (form.getValues(e.field as Path<T>) === undefined) return false
  form.setError(e.field as Path<T>, { message: e.message })
  window.setTimeout(() => showFirstError(document.body))
  return true
}

/** 弹出来填几项的小表单。保存失败时，能标到哪一项就标在那一项上，标不上的写在最下面 */
export function FormDialog<T extends FieldValues>({
  title,
  description,
  schema,
  initial,
  submitText = '保存',
  danger,
  size,
  onSubmit,
  onClose,
  children,
}: {
  title: React.ReactNode
  description?: React.ReactNode
  schema: z.ZodType<T, T>
  initial: DefaultValues<NoInfer<T>>
  submitText?: string
  danger?: boolean
  size?: React.ComponentProps<typeof DialogContent>['size']
  onSubmit: (v: T) => Promise<unknown>
  onClose: () => void
  children: React.ReactNode
}) {
  const id = React.useId()
  const form = useForm<T>({ resolver: zodResolver(schema), defaultValues: initial })
  const [error, setError] = React.useState('')
  const busy = form.formState.isSubmitting
  const submit = async (v: T) => {
    setError('')
    try {
      await onSubmit(v)
      onClose()
    } catch (e) {
      if (!markField(form, e)) setError(errorMessage(e))
    }
  }
  return (
    <Dialog open onOpenChange={(open) => !open && !busy && onClose()}>
      <DialogContent size={size} aria-describedby={description ? undefined : ''}>
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          {description && <DialogDescription>{description}</DialogDescription>}
        </DialogHeader>
        <DialogBody>
          <Form form={form} id={id} onSubmit={submit} className="space-y-4">
            {children}
            {error && <Alert tone="danger">{error}</Alert>}
          </Form>
        </DialogBody>
        <DialogFooter>
          <Button variant="outline" disabled={busy} onClick={onClose}>
            取消
          </Button>
          <Button
            type="submit"
            form={id}
            variant={danger ? 'destructive' : 'default'}
            loading={busy}
          >
            {submitText}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
