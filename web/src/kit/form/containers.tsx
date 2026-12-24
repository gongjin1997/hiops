import * as React from 'react'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Textarea } from '@/components/ui/textarea'
import { Steps } from '@/components/common/steps'
import { msg } from '@/i18n'
import { useElementWidth } from '@/lib/compat/useElementWidth'
import { useBlocker } from '@/lib/router'
import { cn } from '@/lib/utils'
import { DateTimePicker } from '../controls/date-time'
import { DisabledContext, useDisabled } from '../controls/disabled'
import { NumberInput } from '../controls/number-input'
import { PasswordInput } from '../controls/password-input'
import { GROUP_CONTROL, Switch } from '../controls/toggles'
import { useConfirm } from '../feedback/confirm'
import { Notice } from '../feedback/notice'
import { Panel, type PanelProps } from '../layout/panel'
import { Drawer, Modal } from '../overlay/modal'
import { RemoteSelect } from '../select/remote-select'
import { ComboInput, Select } from '../select/select'
import { Form, focusInside, ItemShell, type FormProps } from './form'

/* 表单放在哪里：整页、抽屉、对话框、卡片里；以及没保存就离开时的确认。 */

/** 提交中锁住一块表单，里面的控件全部不可用；外层已经不可用的保持不可用。 */
export function FormLock({ locked, children }: { locked: boolean; children: React.ReactNode }) {
  const outer = useDisabled(undefined)
  return <DisabledContext.Provider value={!!outer || locked}>{children}</DisabledContext.Provider>
}

const leaveQuestion = {
  title: msg.common.leaveTitle,
  content: msg.common.leaveBody,
  okText: msg.common.leave,
  cancelText: msg.common.continueEditing,
  warning: true,
}

/** 有没保存的修改时，点导航、后退、刷新都要先确认。 */
export function useUnsavedGuard(dirty: boolean, onLeave?: () => void) {
  const confirm = useConfirm()
  const blocker = useBlocker(
    ({ currentLocation, nextLocation }) =>
      dirty && currentLocation.pathname !== nextLocation.pathname,
  )
  // 确认离开时先让页面取消在途的请求：地址切换到页面卸载之间还有一次渲染
  const leave = React.useRef(onLeave)
  leave.current = onLeave
  React.useEffect(() => {
    if (blocker.state !== 'blocked') return
    void confirm(leaveQuestion).then((ok) => {
      if (!ok) return blocker.reset()
      leave.current?.()
      blocker.proceed()
    })
  }, [blocker, confirm])
  React.useEffect(() => {
    if (!dirty) return
    const onBefore = (e: BeforeUnloadEvent) => e.preventDefault()
    window.addEventListener('beforeunload', onBefore)
    return () => window.removeEventListener('beforeunload', onBefore)
  }, [dirty])
}

/** 关闭抽屉或对话框前：有修改时先确认。 */
export function useCloseGuard(dirty: boolean, onClose: () => void) {
  const confirm = useConfirm()
  return async () => {
    if (dirty && !(await confirm(leaveQuestion))) return
    onClose()
  }
}

/** 卡片里内联表单的操作行：靠右，主操作在最右。 */
export function FormActions({ children }: { children: React.ReactNode }) {
  return (
    <div className="col-span-full mt-6 flex flex-wrap items-center justify-end gap-2">
      {children}
    </div>
  )
}

/**
 * 表单两栏：左边填，右边的摘要写“将要做什么”。宽度不到 784 时摘要排到表单下面。
 * fill：撑满所在的卡片，中间的竖线贯穿到底。
 */
export function FormColumns({
  children,
  aside,
  fill,
}: {
  children: React.ReactNode
  aside: React.ReactNode
  fill?: boolean
}) {
  const host = React.useRef<HTMLDivElement>(null)
  const width = useElementWidth(host)
  const stacked = width > 0 && width < 784
  return (
    <div
      ref={host}
      data-form-columns={stacked ? 'stacked' : 'side'}
      className={cn('flex min-w-0', stacked && 'flex-col', fill && 'min-h-full')}
    >
      <div className={cn('flex min-w-0 flex-[2_1_0%] flex-col gap-5', stacked ? 'pb-6' : 'pr-8')}>
        {children}
      </div>
      <aside
        className={cn('min-w-0', stacked ? 'border-t pt-6' : 'min-w-[280px] flex-1 border-l pl-8')}
      >
        <div className={cn('flex flex-col gap-6', !stacked && 'sticky top-0')}>{aside}</div>
      </aside>
    </div>
  )
}

export interface FormPageProps extends Pick<
  PanelProps,
  'extra' | 'tabs' | 'status' | 'aria-label'
> {
  children: React.ReactNode
  /** 摘要：对象、关键参数、目标主机、预检结果、流程预览 */
  aside: React.ReactNode
  /** 底边的操作：取消在左，主操作在最右 */
  actions: React.ReactNode
  /** 服务端返回的、不属于某个字段的错误 */
  error?: React.ReactNode
  errorAction?: React.ReactNode
  /** 保存失败后把焦点移到错误上，读屏会念出来 */
  errorRef?: React.Ref<HTMLDivElement>
  steps?: {
    current: number
    items: { key?: string; title: React.ReactNode; content?: React.ReactNode }[]
  }
}

/** 整页表单：一张填满的卡片，操作贴着底边，内容在卡片里滚动。 */
export function FormPage({
  children,
  aside,
  actions,
  error,
  errorAction,
  errorRef,
  steps,
  status,
  ...panel
}: FormPageProps) {
  return (
    <Panel
      {...panel}
      status={error ? undefined : status}
      footer={
        <>
          {error && (
            <div
              className="mr-auto min-w-0 flex-1 outline-none"
              ref={errorRef}
              tabIndex={errorRef ? -1 : undefined}
            >
              <Notice type="error" action={errorAction}>
                {error}
              </Notice>
            </div>
          )}
          {actions}
        </>
      }
    >
      {steps && (
        <div className="mb-8 max-w-3xl">
          <Steps
            size="sm"
            current={steps.current}
            items={steps.items.map((s) => ({ title: s.title, description: s.content }))}
          />
        </div>
      )}
      <FormColumns aside={aside} fill={!steps}>
        {children}
      </FormColumns>
    </Panel>
  )
}

/** 摘要里的一节。 */
export function AsideSection({
  title,
  extra,
  children,
}: {
  title: React.ReactNode
  extra?: React.ReactNode
  children: React.ReactNode
}) {
  return (
    <section className="flex min-w-0 flex-col gap-3 text-sm">
      <div className="flex items-center justify-between gap-2">
        <h3 className="text-15 font-semibold">{title}</h3>
        {extra}
      </div>
      {children}
    </section>
  )
}

/** 编号步骤（流程预览）：序号、名称、一行说明。只是说明顺序，没有进度。 */
export function NumberedSteps({
  items,
}: {
  items: {
    key: string
    title: React.ReactNode
    detail?: React.ReactNode
    extra?: React.ReactNode
  }[]
}) {
  return (
    <ol className="flex flex-col">
      {items.map((it, i) => (
        <li key={it.key} className="relative flex gap-3 pb-4 text-sm last:pb-0">
          {i < items.length - 1 && (
            <span aria-hidden className="absolute bottom-1 left-[11px] top-7 w-px bg-border" />
          )}
          <span
            aria-hidden
            className="flex size-6 shrink-0 items-center justify-center rounded-full bg-muted text-2xs font-medium tabular-nums text-muted-foreground"
          >
            {i + 1}
          </span>
          <div className="min-w-0 pt-0.5">
            <div>{it.title}</div>
            {it.detail && <div className="mt-0.5 text-13 text-muted-foreground">{it.detail}</div>}
            {it.extra}
          </div>
        </li>
      ))}
    </ol>
  )
}

/** 能自动关联标签和错误说明的控件。业务组件不在内：它们的 id 往往是对象编号，不能替换成控件编号。 */
const LABELABLE = new Set<unknown>([
  Input,
  Textarea,
  PasswordInput,
  NumberInput,
  Select,
  ComboInput,
  RemoteSelect,
  DateTimePicker,
  Switch,
])

/**
 * 值由页面自己管、不经表单收集的字段。外观和 Form.Item 一样，但没有下边距，间距由外层给。
 * 子元素是单个控件时，标签和错误自动和它关联。
 */
export function Field({
  label,
  required,
  error,
  help,
  htmlFor,
  children,
  className,
  ...data
}: {
  label?: React.ReactNode
  required?: boolean
  /** 校验错误：控件标红，文字显示在下方 */
  error?: React.ReactNode
  /** 没有错误时控件下方的说明 */
  help?: React.ReactNode
  /** 子元素是组合（输入框加按钮）时，写在里面那个输入框的 id */
  htmlFor?: string
  className?: string
  children: React.ReactNode
  [data: `data-${string}`]: string | undefined
}) {
  const auto = React.useId()
  const kids = React.Children.toArray(children)
  const only =
    kids.length === 1 && React.isValidElement<Record<string, unknown>>(kids[0]) ? kids[0] : null
  const group = !!only && !!(only.type as unknown as Record<symbol, unknown>)[GROUP_CONTROL]
  const isControl = !!only && (group || LABELABLE.has(only.type))
  const ownId = isControl && typeof only.props.id === 'string' ? only.props.id : undefined
  const single = isControl && !htmlFor && !ownId && !group
  return (
    <ItemShell
      {...data}
      data-field={data['data-field'] ?? ''}
      className={cn('mb-0', className)}
      label={label}
      required={required}
      errors={[]}
      validateStatus={error ? 'error' : ''}
      help={error || help || undefined}
      controlId={htmlFor ?? ownId ?? (single ? auto : undefined)}
      group={group}
      live
    >
      {(link) =>
        isControl && !htmlFor
          ? React.cloneElement(only, {
              ...(single ? { id: auto } : null),
              ...(link.labelledBy && only.props['aria-label'] === undefined
                ? { 'aria-labelledby': link.labelledBy }
                : null),
              ...(error ? { 'aria-invalid': true } : null),
              ...(link.describedBy ? { 'aria-describedby': link.describedBy } : null),
            })
          : children
      }
    </ItemShell>
  )
}

/** 设置表单：集成配置、环境设置这类排在卡片里的表单，宽屏上字段排两栏，不让右半边空着。 */
export function SettingsForm<V = unknown>({
  className,
  children,
  ...props
}: FormProps<V> & { children: React.ReactNode }) {
  return (
    <Form<V>
      {...props}
      className={cn(
        '[&>.contents]:grid [&>.contents]:gap-x-6 lg:[&>.contents]:grid-cols-2',
        className,
      )}
    >
      {children}
    </Form>
  )
}

/** 表单里的分组标题。 */
export function FormSection({ children }: { children: React.ReactNode }) {
  return <h3 className="col-span-full mb-4 mt-8 text-15 font-semibold first:mt-0">{children}</h3>
}

/** 可以增删的一组字段：标题在左，这一组自己的操作（删除、上移、下移）在右。 */
export function FormGroup({
  title,
  extra,
  children,
}: {
  title: React.ReactNode
  extra?: React.ReactNode
  children: React.ReactNode
}) {
  const id = React.useId()
  return (
    <section
      role="group"
      aria-labelledby={id}
      className="border-t py-4 first:border-t-0 first:pt-0"
    >
      <div className="mb-3 flex min-h-8 items-center justify-between gap-2">
        <span id={id} className="text-sm font-medium">
          {title}
        </span>
        {extra && <div className="flex items-center gap-1">{extra}</div>}
      </div>
      {children}
    </section>
  )
}

interface OverlayFormProps {
  open: boolean
  title: React.ReactNode
  onClose: () => void
  onSubmit: () => void
  submitting?: boolean
  submitText?: React.ReactNode
  cancelText?: React.ReactNode
  error?: React.ReactNode
  dirty?: boolean
  danger?: boolean
  children: React.ReactNode
  /** 只读查看时不显示保存 */
  readOnly?: boolean
  /** 取消前面的次要操作，如“测试连接” */
  extraFooter?: React.ReactNode
}

function FormButtons({
  onClose,
  onSubmit,
  submitting,
  submitText,
  cancelText,
  danger,
  readOnly,
  extraFooter,
}: Pick<
  OverlayFormProps,
  'onSubmit' | 'submitting' | 'submitText' | 'cancelText' | 'danger' | 'readOnly' | 'extraFooter'
> & { onClose: () => void }) {
  return (
    <>
      {extraFooter}
      <Button variant="outline" onClick={onClose} disabled={submitting}>
        {cancelText ?? (readOnly ? msg.common.close : msg.common.cancel)}
      </Button>
      {!readOnly && (
        <Button
          variant={danger ? 'destructive' : 'default'}
          loading={submitting}
          onClick={onSubmit}
        >
          {submitText ?? msg.common.save}
        </Button>
      )}
    </>
  )
}

/** 抽屉表单：6 到 15 个字段。宽 720；简单的 480；带编辑器或表格的 960。 */
export function FormDrawer({
  open,
  title,
  onClose,
  error,
  dirty,
  children,
  size = 720,
  ...buttons
}: OverlayFormProps & { size?: 480 | 720 | 960 }) {
  const close = useCloseGuard(!!dirty && !buttons.submitting, onClose)
  return (
    <Drawer
      open={open}
      title={title}
      size={size}
      onClose={() => void close()}
      locked={buttons.submitting}
      footer={
        <>
          {error && (
            <div className="mr-auto min-w-0 flex-1 basis-64">
              <Notice type="error">{error}</Notice>
            </div>
          )}
          <FormButtons {...buttons} onClose={() => void close()} />
        </>
      }
    >
      <FormLock locked={!!buttons.submitting}>{children}</FormLock>
    </Drawer>
  )
}

/** 对话框表单：不超过 5 个字段。宽 520；导入、对比 800。 */
export function FormModal({
  open,
  title,
  onClose,
  error,
  dirty,
  children,
  width = 520,
  ...buttons
}: OverlayFormProps & { width?: 520 | 800 }) {
  const close = useCloseGuard(!!dirty && !buttons.submitting, onClose)
  return (
    <Modal
      open={open}
      title={title}
      width={width}
      onClose={() => void close()}
      locked={buttons.submitting}
      maskClosable={!dirty}
      footer={<FormButtons {...buttons} onClose={() => void close()} />}
    >
      <FormLock locked={!!buttons.submitting}>{children}</FormLock>
      {error && (
        <div className="mt-4">
          <Notice type="error">{error}</Notice>
        </div>
      )}
    </Modal>
  )
}

/**
 * 用 Field 拼的表单：提交没通过时滚到第一个出错的字段并聚焦。
 * root 包住这些字段；error 是服务端返回的错误，出现时定位一次；返回的函数在每次点提交时调用。
 */
export function useErrorFocus(root: React.RefObject<HTMLElement | null>, error?: unknown) {
  const [round, setRound] = React.useState(0)
  React.useEffect(() => {
    if (round && !focusError(root.current))
      root.current?.querySelector('[role="alert"]')?.scrollIntoView?.({ block: 'center' })
  }, [round, root])
  React.useEffect(() => {
    if (error) focusError(root.current)
  }, [error, root])
  return React.useCallback(() => setRound((n) => n + 1), [])
}

function focusError(root: HTMLElement | null) {
  const items = Array.from(root?.querySelectorAll<HTMLElement>('[data-form-item]') ?? [])
  const wrong = (el: HTMLElement) =>
    el.hasAttribute('data-invalid') || !!el.querySelector('[role="alert"]')
  // 字段可以套字段（一组可增删的行）：取最里面出错的那个，不停在整组的第一个输入框上
  const field = items.find(
    (el) => wrong(el) && !items.some((inner) => inner !== el && el.contains(inner) && wrong(inner)),
  )
  if (!field) return false
  field.scrollIntoView?.({ block: 'center' })
  focusInside(field)
  return true
}

/** 填写理由（终止、跳过、豁免、立即执行、回放）：默认必填，至少 min 个字。 */
export function ReasonModal({
  open,
  title,
  label,
  placeholder,
  submitText,
  danger,
  min = 2,
  optional,
  submitting,
  onClose,
  onSubmit,
  children,
}: {
  open: boolean
  title: React.ReactNode
  label?: string
  placeholder?: string
  submitText?: React.ReactNode
  danger?: boolean
  min?: number
  /** 可以不填，空着也能提交 */
  optional?: boolean
  submitting?: boolean
  onClose: () => void
  onSubmit: (reason: string) => unknown
  /** 理由上方的说明（影响范围等） */
  children?: React.ReactNode
}) {
  const [form] = Form.useForm<{ reason: string }>()
  React.useEffect(() => {
    if (open) form.resetFields()
  }, [open, form])
  const submit = () =>
    void form
      .validateFields()
      .then((v) => onSubmit((v.reason ?? '').trim()))
      .catch(() => undefined)
  return (
    <FormModal
      open={open}
      title={title}
      submitText={submitText ?? msg.common.ok}
      submitting={submitting}
      danger={danger}
      onClose={onClose}
      onSubmit={submit}
    >
      {children && <div className="mb-4 text-sm">{children}</div>}
      <Form form={form} onFinish={submit}>
        <Form.Item
          name="reason"
          label={label ?? msg.common.reason}
          rules={[
            {
              validator: (_, v: string | undefined) => {
                const n = (v ?? '').trim().length
                if (n === 0)
                  return optional
                    ? Promise.resolve()
                    : Promise.reject(new Error(msg.common.reasonRequired))
                if (!optional && n < min)
                  return Promise.reject(new Error(msg.common.reasonMin(min)))
                return Promise.resolve()
              },
            },
          ]}
          required={!optional}
        >
          <Textarea
            rows={3}
            placeholder={
              placeholder ??
              (optional ? msg.common.reasonOptionalPlaceholder : msg.common.reasonPlaceholder)
            }
            showCount
            maxLength={500}
          />
        </Form.Item>
      </Form>
    </FormModal>
  )
}
