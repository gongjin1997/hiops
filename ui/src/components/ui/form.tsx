import { Slot } from '@radix-ui/react-slot'
import * as React from 'react'
import {
  Controller,
  FormProvider,
  useFormContext,
  type ControllerProps,
  type ControllerRenderProps,
  type FieldErrors,
  type FieldPath,
  type FieldValues,
  type UseFormReturn,
} from 'react-hook-form'
import { cn } from '@/lib/utils'
import { Label } from './label'

/**
 * 表单：react-hook-form + zod。推荐写法见 src/modules/settings/site.tsx；弹窗里的小表单用 components/common/form-dialog。
 *
 *   const form = useForm({ resolver: zodResolver(schema), defaultValues })
 *   <Form form={form} onSubmit={save}>
 *     <FormGrid>
 *       <Field name="name" label="名称" required>{(f) => <Input {...f} />}</Field>
 *     </FormGrid>
 *   </Form>
 */
export function Form<TIn extends FieldValues, TOut = TIn>({
  form,
  onSubmit,
  onInvalid,
  children,
  className,
  id,
}: {
  // eslint-disable-next-line @typescript-eslint/no-explicit-any
  form: UseFormReturn<TIn, any, TOut>
  onSubmit: (values: TOut) => unknown
  /** 校验没过时先做什么，例如把收起来的部分展开；做完会滚到第一处错误 */
  onInvalid?: (errors: FieldErrors<TIn>) => void
  children: React.ReactNode
  className?: string
  id?: string
}) {
  return (
    <FormProvider {...form}>
      <form
        id={id}
        noValidate
        className={cn('space-y-5', className)}
        onSubmit={(e) => {
          const el = e.currentTarget
          void form.handleSubmit(onSubmit, (errors) => {
            onInvalid?.(errors)
            window.setTimeout(() => showFirstError(el))
          })(e)
        }}
      >
        {children}
      </form>
    </FormProvider>
  )
}

/** 滚到第一处标了错误的输入项 */
export function showFirstError(root: HTMLElement | null) {
  const bad = root?.querySelector<HTMLElement>('[aria-invalid="true"]')
  bad?.scrollIntoView({ block: 'center' })
  bad?.focus({ preventScroll: true })
}

interface FieldContextValue {
  name: string
  id: string
}
const FieldContext = React.createContext<FieldContextValue | null>(null)

export function useFieldState() {
  const ctx = React.useContext(FieldContext)
  const { getFieldState, formState } = useFormContext()
  if (!ctx) throw new Error('useFieldState 必须在 <FormField> 内使用')
  const state = getFieldState(ctx.name, formState)
  return {
    ...state,
    id: ctx.id,
    name: ctx.name,
    itemId: `${ctx.id}-item`,
    descriptionId: `${ctx.id}-description`,
    messageId: `${ctx.id}-message`,
  }
}

/** 底层：受控字段（同 shadcn），需要完全自定义布局时用 */
export function FormField<T extends FieldValues, N extends FieldPath<T>>(
  props: ControllerProps<T, N>,
) {
  const id = React.useId()
  return (
    <FieldContext.Provider value={{ name: props.name, id }}>
      <Controller {...props} />
    </FieldContext.Provider>
  )
}

export const FormItem = React.forwardRef<HTMLDivElement, React.HTMLAttributes<HTMLDivElement>>(
  ({ className, ...props }, ref) => (
    <div ref={ref} className={cn('grid content-start gap-1.5', className)} {...props} />
  ),
)
FormItem.displayName = 'FormItem'

export function FormLabel({
  className,
  required,
  ...props
}: React.ComponentPropsWithoutRef<typeof Label>) {
  const { error, itemId } = useFieldState()
  return (
    <Label
      htmlFor={itemId}
      required={required}
      className={cn(error && 'text-destructive', className)}
      {...props}
    />
  )
}

export const FormControl = React.forwardRef<
  React.ElementRef<typeof Slot>,
  React.ComponentPropsWithoutRef<typeof Slot>
>((props, ref) => {
  const { error, itemId, descriptionId, messageId } = useFieldState()
  return (
    <Slot
      ref={ref}
      id={itemId}
      aria-describedby={error ? `${descriptionId} ${messageId}` : descriptionId}
      aria-invalid={!!error}
      {...props}
    />
  )
})
FormControl.displayName = 'FormControl'

export function FormDescription({
  className,
  ...props
}: React.HTMLAttributes<HTMLParagraphElement>) {
  const { descriptionId } = useFieldState()
  return (
    <p
      id={descriptionId}
      className={cn('text-xs leading-5 text-muted-foreground', className)}
      {...props}
    />
  )
}

export function FormMessage({
  className,
  children,
  ...props
}: React.HTMLAttributes<HTMLParagraphElement>) {
  const { error, messageId } = useFieldState()
  const body = error ? String(error.message ?? '') : children
  if (!body) return null
  return (
    <p
      id={messageId}
      role={error ? 'alert' : undefined}
      className={cn('text-xs leading-5 text-destructive', className)}
      {...props}
    >
      {body}
    </p>
  )
}

/**
 * 常用写法的简化封装：标签 + 控件 + 说明 + 错误，一行搞定。
 * children 是渲染函数，拿到 field（value / onChange / onBlur / name / ref）。
 */
export function Field<T extends FieldValues = FieldValues, N extends FieldPath<T> = FieldPath<T>>({
  name,
  label,
  required,
  description,
  className,
  children,
  span,
}: {
  name: N
  label?: React.ReactNode
  required?: boolean
  description?: React.ReactNode
  className?: string
  /** 在 FormGrid 里占满整行 */
  span?: 'full'
  children: (field: ControllerRenderProps<T, N>) => React.ReactElement
}) {
  const { control } = useFormContext<T>()
  return (
    <FormField
      control={control}
      name={name}
      render={({ field, fieldState }) => (
        <FormItem className={cn(span === 'full' && 'sm:col-span-full', className)}>
          {label && <FormLabel required={required}>{label}</FormLabel>}
          <FormControl>{children(field)}</FormControl>
          {/* 出错时用错误信息替换说明，避免两行字叠在一起 */}
          {description && !fieldState.error && <FormDescription>{description}</FormDescription>}
          <FormMessage />
        </FormItem>
      )}
    />
  )
}

/** 表单栅格：手机一列，桌面按 cols 分列 */
export function FormGrid({
  cols = 2,
  className,
  children,
}: {
  cols?: 1 | 2 | 3
  className?: string
  children: React.ReactNode
}) {
  return (
    <div
      className={cn(
        'grid gap-x-5 gap-y-4',
        cols === 2 && 'sm:grid-cols-2',
        cols === 3 && 'sm:grid-cols-2 lg:grid-cols-3',
        className,
      )}
    >
      {children}
    </div>
  )
}

/** 表单分组：左侧标题说明，右侧字段（大屏），小屏上下排列 */
export function FormSection({
  title,
  description,
  children,
  className,
}: {
  title: React.ReactNode
  description?: React.ReactNode
  children: React.ReactNode
  className?: string
}) {
  return (
    <section
      className={cn(
        'grid gap-4 border-b pb-6 last:border-0 last:pb-0 lg:grid-cols-[220px_minmax(0,1fr)] lg:gap-8',
        className,
      )}
    >
      <div className="space-y-1">
        <h2 className="text-15 font-semibold">{title}</h2>
        {description && <p className="text-xs leading-5 text-muted-foreground">{description}</p>}
      </div>
      <div className="min-w-0">{children}</div>
    </section>
  )
}
