import { zodResolver } from '@hookform/resolvers/zod'
import { useForm } from 'react-hook-form'
import { toast } from 'sonner'
import { z } from 'zod'
import { PasswordInput } from '@/components/common/password-input'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogBody,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Field, Form } from '@/components/ui/form'
import { errorMessage, isApiError } from '@/lib/http'
import { authApi } from './api'

const schema = z
  .object({
    old: z.string().min(1, '请输入现在的密码'),
    password: z.string().min(6, '新密码不到 6 位'),
    again: z.string(),
  })
  .refine((v) => v.password === v.again, { path: ['again'], message: '两次输入的不一样' })
type Values = z.infer<typeof schema>

/** 修改自己的密码。保存后别处的登录全部退出，这里不用重新登录 */
export function PasswordForm({
  old = '',
  oldLabel = '原密码',
  submitText = '保存新密码',
  onDone,
}: {
  old?: string
  oldLabel?: string
  submitText?: string
  onDone: () => unknown
}) {
  const form = useForm<Values>({
    resolver: zodResolver(schema),
    defaultValues: { old, password: '', again: '' },
  })
  const save = async (v: Values) => {
    try {
      await authApi.changePassword({ old: v.old, password: v.password })
      await onDone()
    } catch (e) {
      const field = isApiError(e) && e.field === 'old' ? 'old' : 'password'
      form.setError(field, { message: errorMessage(e) })
    }
  }
  return (
    <Form form={form} onSubmit={save} className="space-y-4">
      <Field<Values, 'old'> name="old" label={oldLabel}>
        {(f) => <PasswordInput {...f} autoComplete="current-password" autoFocus={!old} />}
      </Field>
      <Field<Values, 'password'> name="password" label="新密码" description="至少 6 位">
        {(f) => <PasswordInput {...f} autoComplete="new-password" autoFocus={!!old} />}
      </Field>
      <Field<Values, 'again'> name="again" label="再输一遍">
        {(f) => <PasswordInput {...f} autoComplete="new-password" />}
      </Field>
      <Button type="submit" className="w-full" loading={form.formState.isSubmitting}>
        {submitText}
      </Button>
    </Form>
  )
}

export function PasswordDialog({
  open,
  onOpenChange,
}: {
  open: boolean
  onOpenChange: (open: boolean) => void
}) {
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent size="sm">
        <DialogHeader>
          <DialogTitle>修改密码</DialogTitle>
          <DialogDescription>保存后，你在别处的登录会退出。</DialogDescription>
        </DialogHeader>
        <DialogBody className="pb-5">
          <PasswordForm
            onDone={() => {
              toast.success('密码已修改，别处的登录已退出')
              onOpenChange(false)
            }}
          />
        </DialogBody>
      </DialogContent>
    </Dialog>
  )
}
