import * as TabsPrimitive from '@radix-ui/react-tabs'
import { ChevronDown } from 'lucide-react'
import * as React from 'react'
import { Button, ButtonSizeContext } from '@/components/ui/button'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import { msg } from '@/i18n'
import { usePhone } from '@/lib/compat/useMedia'
import { useNavigate } from '@/lib/router'
import { cn } from '@/lib/utils'
import type { Topic } from '@/lib/kind'
import { SectionHeading, UnderHeading } from '../display/heading'
import { TopicIcon } from '../display/kind'
import { StatusDot } from '../display/status'
import { Loading } from '../feedback/states'
import { useEdgeFade } from './edge-fade'
import { usePaneSize } from './resize'

/*
 * 页面布局。内容区是一列卡片，最后一张默认填满剩余高度，滚动只发生在卡片里面，表头、页签和操作行一直看得见。
 * 视口太矮（低于 600）或手机宽度时改成按内容排、整页滚动：flow 这个 Tailwind 变体就是这个条件（tailwind.config.ts）。
 */

export interface PanelTab {
  key: string
  label: React.ReactNode
  /** 计数；0 也显示，说明查过、确实没有 */
  count?: number
  /** 写进地址的页签：切换时替换当前地址，刷新和分享都能回到这里 */
  to?: string
}

/** 页签条：下划线样式。Panel 的卡片头和正文里的二级页签都用它。 */
export function TabStrip({
  items,
  active,
  onChange,
  size = 'default',
  className,
  'aria-label': ariaLabel,
}: {
  items: PanelTab[]
  active: string
  onChange?: (key: string) => void
  size?: 'sm' | 'default'
  className?: string
  'aria-label'?: string
}) {
  const strip = React.useRef<HTMLDivElement>(null)
  const fade = useEdgeFade(strip, items.length)
  React.useLayoutEffect(() => {
    // 页签多到要横向滚动时，把当前页签滚进来
    const el = strip.current
    const on = el?.querySelector<HTMLElement>('[data-state="active"]')
    if (!el || !on) return
    if (
      on.offsetLeft < el.scrollLeft ||
      on.offsetLeft + on.offsetWidth > el.scrollLeft + el.clientWidth
    )
      el.scrollLeft = on.offsetLeft - 24
  }, [active])
  return (
    <TabsPrimitive.Root
      value={active}
      onValueChange={(v) => onChange?.(v)}
      activationMode="manual"
      className={cn('min-w-0', className)}
    >
      <TabsPrimitive.List
        ref={strip}
        style={fade}
        aria-label={ariaLabel}
        className="scrollbar-none flex items-stretch gap-5 overflow-x-auto"
      >
        {items.map((t) => (
          <TabsPrimitive.Trigger
            key={t.key}
            value={t.key}
            className={cn(
              'group/tab relative inline-flex shrink-0 items-center gap-1.5 whitespace-nowrap font-medium text-muted-foreground transition-colors hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring data-[state=active]:text-foreground',
              size === 'sm' ? 'h-9 text-13' : 'h-12 text-sm',
            )}
          >
            {t.label}
            {t.count !== undefined && (
              <span className="min-w-5 rounded-full bg-fill px-1.5 text-center text-2xs font-medium tabular-nums leading-[18px] text-muted-foreground group-data-[state=active]/tab:bg-selected group-data-[state=active]/tab:text-foreground">
                {t.count > 999 ? '999+' : t.count}
              </span>
            )}
            <span
              aria-hidden
              className="absolute inset-x-0 bottom-0 h-0.5 scale-x-0 bg-check transition-transform duration-200 group-data-[state=active]/tab:scale-x-100"
            />
          </TabsPrimitive.Trigger>
        ))}
      </TabsPrimitive.List>
    </TabsPrimitive.Root>
  )
}

export interface PanelProps {
  /** 分区标题：页面只有一张卡片时不写 */
  title?: React.ReactNode
  /** 标题后面的补充说明 */
  subtitle?: React.ReactNode
  /** 卡片头右侧的链接或按钮 */
  extra?: React.ReactNode
  tabs?: {
    items: PanelTab[]
    active: string
    onChange?: (key: string) => void
    extra?: React.ReactNode
  }
  /** 贴在卡片底边的操作行，主操作在最右 */
  footer?: React.ReactNode
  /** 操作行左侧的一句状态，如“有未保存的修改” */
  status?: React.ReactNode
  /** fill 填满剩余高度、内容在卡片里滚动（默认）；auto 按内容；fit 按内容，放不下时自己缩并滚动 */
  height?: 'fill' | 'auto' | 'fit'
  /** 并排时的宽度：side 320、wide 480，不写则平分 */
  width?: 'side' | 'wide'
  /** none：内容自带内边距（表格、分栏、编辑器） */
  padding?: 'default' | 'none'
  /** plain：没有外框，用在分栏的栏里和抽屉里 */
  variant?: 'card' | 'plain'
  loading?: boolean
  className?: string
  id?: string
  'aria-label'?: string
  ref?: React.Ref<HTMLElement>
  tabIndex?: number
  children?: React.ReactNode
}

/** 阻止操作的原因可能很长。操作行只占一行，触屏和键盘也能查看全文。 */
export function PanelReason({ reason }: { reason: string }) {
  return (
    <Popover key={reason}>
      <PopoverTrigger asChild>
        <Button
          variant="quiet"
          size="sm"
          title={reason}
          className="min-w-0 max-w-full justify-start font-normal"
        >
          <StatusDot tone="warning">{reason}</StatusDot>
          <ChevronDown aria-hidden />
        </Button>
      </PopoverTrigger>
      <PopoverContent
        align="start"
        side="top"
        collisionPadding={12}
        aria-label={msg.common.detail}
        tabIndex={0}
        className="max-h-[min(50vh,var(--radix-popover-content-available-height))] max-w-[calc(100vw-24px)] overflow-auto whitespace-pre-wrap text-sm [overflow-wrap:anywhere]"
      >
        {reason}
      </PopoverContent>
    </Popover>
  )
}

const PanelHeight = React.createContext<PanelProps['height']>(undefined)
/** 外层卡片按什么方式定高：表格据此决定自己是填满还是按内容 */
export const usePanelHeight = () => React.useContext(PanelHeight)

export function Panel({
  title,
  subtitle,
  extra,
  tabs,
  footer,
  status,
  height = 'fill',
  width,
  padding = 'default',
  variant = 'card',
  loading,
  className,
  children,
  ref,
  ...rest
}: PanelProps) {
  const navigate = useNavigate()
  const change =
    tabs?.onChange ??
    ((key: string) => {
      const to = tabs?.items.find((t) => t.key === key)?.to
      if (to) void navigate(to, { replace: true })
    })
  const labelled = !!rest['aria-label']
  const card = variant === 'card'
  return (
    <section
      {...rest}
      ref={ref}
      role={labelled ? 'region' : undefined}
      data-panel={variant}
      className={cn(
        'flex min-w-0 flex-col outline-none',
        card && 'rounded-xl border bg-card',
        card && padding === 'none' && 'overflow-hidden',
        height === 'fill' &&
          'min-h-[240px] flex-1 basis-0 flow:min-h-0 flow:flex-none flow:basis-auto',
        height === 'auto' && 'shrink-0 grow-0 basis-auto',
        height === 'fit' && 'min-h-[112px] shrink grow-0 basis-auto flow:shrink-0',
        width === 'side' && 'w-80 flex-none basis-auto max-lg:w-full',
        width === 'wide' && 'w-[480px] flex-none basis-auto max-lg:w-full',
        className,
      )}
    >
      {(title || extra) && (
        <header
          className={cn(
            'flex min-h-12 shrink-0 flex-wrap items-center gap-x-4 gap-y-1 px-5 py-2 max-md:px-4',
            tabs ? 'pb-0' : 'border-b',
          )}
        >
          <div className="flex min-w-0 flex-1 flex-wrap items-baseline gap-x-3">
            {title && <h2 className="text-15 font-semibold">{title}</h2>}
            {subtitle && (
              // 手机上没有悬停，说明换行写全
              <span className="min-w-0 truncate text-13 text-muted-foreground max-md:whitespace-normal">
                {subtitle}
              </span>
            )}
          </div>
          {extra && (
            <div className="flex max-w-full shrink-0 flex-wrap items-center gap-2">
              <ButtonSizeContext.Provider value="sm">{extra}</ButtonSizeContext.Provider>
            </div>
          )}
        </header>
      )}
      {tabs && (
        // 手机上页签和操作放不进一行时，操作换到页签下面，不把页签挤没
        <div className="flex shrink-0 items-center gap-x-4 border-b px-5 max-md:flex-wrap max-md:px-4">
          <TabStrip
            items={tabs.items}
            active={tabs.active}
            onChange={change}
            className="flex-1 max-md:max-w-full max-md:basis-auto"
            aria-label={rest['aria-label']}
          />
          {tabs.extra && (
            <div className="flex shrink-0 items-center gap-2 max-md:ml-auto max-md:max-w-full max-md:flex-wrap max-md:py-2">
              <ButtonSizeContext.Provider value="sm">{tabs.extra}</ButtonSizeContext.Provider>
            </div>
          )}
        </div>
      )}
      <PanelHeight.Provider value={height}>
        <div
          data-panel-body=""
          className={cn(
            'flex min-w-0 flex-col',
            height !== 'auto' && 'min-h-0 flex-1 overflow-auto flow:overflow-visible',
            padding === 'default' && 'p-5 max-md:p-4',
          )}
        >
          {loading ? (
            <Loading rows={6} className={padding === 'none' ? 'p-5' : undefined} />
          ) : title ? (
            <UnderHeading>{children}</UnderHeading>
          ) : (
            children
          )}
        </div>
      </PanelHeight.Provider>
      {footer && (
        <footer className="flex min-h-14 shrink-0 flex-wrap items-center justify-end gap-2 border-t px-5 py-2.5 max-md:px-4">
          {status && (
            <span className="min-w-0 max-w-full grow basis-32 text-13 text-muted-foreground">
              {status}
            </span>
          )}
          <div
            className={
              status
                ? 'flex min-w-0 max-w-full flex-wrap items-center justify-end gap-2'
                : 'contents'
            }
          >
            {footer}
          </div>
        </footer>
      )}
    </section>
  )
}

/** 一行并排的卡片，等高；窄屏改成上下排。 */
export function PanelRow({
  children,
  height = 'fill',
}: {
  children: React.ReactNode
  height?: 'fill' | 'auto'
}) {
  return (
    <div
      data-panel-row={height}
      className={cn(
        'flex min-w-0 gap-4 max-lg:flex-col',
        height === 'fill'
          ? 'min-h-0 flex-1 basis-0 flow:flex-none flow:basis-auto max-lg:min-h-fit max-lg:flex-none max-lg:basis-auto'
          : 'shrink-0',
      )}
    >
      {children}
    </div>
  )
}

/** 并排中的一列卡片；grow 决定几列之间的宽度比例。 */
export function PanelColumn({
  children,
  width,
  grow,
}: {
  children: React.ReactNode
  width?: 'side' | 'wide'
  grow?: number
}) {
  return (
    <div
      data-panel-column=""
      className={cn(
        'flex min-h-0 min-w-0 flex-col gap-4',
        width === 'side'
          ? 'w-80 flex-none max-lg:w-full'
          : width === 'wide'
            ? 'w-[480px] flex-none max-lg:w-full'
            : 'flex-1 basis-0 max-lg:flex-none max-lg:basis-auto',
      )}
      style={grow && !width ? { flexGrow: grow } : undefined}
    >
      {children}
    </div>
  )
}

export interface SplitPanelProps extends Omit<PanelProps, 'padding' | 'children'> {
  /** 侧栏：对象列表、目录树、步骤树 */
  side: React.ReactNode
  /** 手机上把侧栏收成一行按钮，点开再看；侧栏是 SideList 时不用写，它自己会收 */
  phoneSideLabel?: string
  children: React.ReactNode
}

/** 一张卡片里左右两栏：中间的分隔线可以拖动，每栏各自滚动。手机上改成上下排。 */
export function SplitPanel({ side, phoneSideLabel, children, ...panel }: SplitPanelProps) {
  const phone = usePhone()
  const { size, handle } = usePaneSize({ initial: 272, min: 200, max: 560 })
  const [open, setOpen] = React.useState(false)
  const id = React.useId()
  const fold = phone && !!phoneSideLabel
  const pane = React.useRef<HTMLDivElement>(null)
  // 手机上展开侧栏时直接滚到当前步骤，它前面的对象信息往回滚就能看到
  React.useEffect(() => {
    const box = pane.current
    const step = fold && open && box?.querySelector('[aria-current="step"]')
    if (box && step)
      box.scrollTop += step.getBoundingClientRect().top - box.getBoundingClientRect().top - 8
  }, [fold, open])

  // 两栏始终留在同一层。切换宽度时不重建编辑表单和抽屉。
  return (
    <Panel {...panel} padding="none">
      <div className={phone ? 'flex min-w-0 flex-col' : 'flex min-h-0 flex-1'}>
        {fold && (
          <button
            type="button"
            aria-expanded={open}
            aria-controls={id}
            className="flex h-12 w-full items-center justify-between border-b px-4 text-sm font-medium"
            onClick={() => setOpen(!open)}
          >
            {phoneSideLabel}
            <ChevronDown
              aria-hidden
              className={cn(
                'size-4 text-muted-foreground transition-transform',
                open && 'rotate-180',
              )}
            />
          </button>
        )}
        <div
          ref={pane}
          data-split-pane="side"
          id={id}
          hidden={fold && !open}
          className={
            phone
              ? cn('min-w-0 border-b', fold && 'max-h-[50vh] overflow-auto')
              : 'flex min-h-0 min-w-0 shrink-0 flex-col overflow-auto'
          }
          style={phone ? undefined : { width: size }}
        >
          {side}
        </div>
        {!phone && (
          <div
            {...handle}
            className="group/bar relative w-px shrink-0 cursor-col-resize bg-border outline-none transition-colors before:absolute before:inset-y-0 before:-left-1.5 before:w-3 hover:bg-control focus-visible:bg-ring"
          />
        )}
        <div
          data-split-pane="main"
          className={cn('flex min-w-0 flex-col', !phone && 'min-h-0 flex-1 overflow-auto')}
        >
          {children}
        </div>
      </div>
    </Panel>
  )
}

/** 正文里的二级页签。 */
export function SubTabs({
  items,
  active,
  onChange,
  'aria-label': ariaLabel,
}: {
  items: PanelTab[]
  active: string
  onChange: (key: string) => void
  'aria-label'?: string
}) {
  return (
    <div className="flex shrink-0 items-center gap-4 border-b px-5 max-md:px-4 md:[[data-drawer]_&]:px-6">
      <TabStrip
        size="sm"
        items={items}
        active={active}
        onChange={onChange}
        className="flex-1"
        aria-label={ariaLabel}
      />
    </div>
  )
}

/** 栏里的一段内容：自带内边距，里面竖排、间距 16。 */
export function PaneSection({ children }: { children: React.ReactNode }) {
  // 左栏里和对象摘要、步骤树同一条左边线
  return (
    <div className="flex shrink-0 flex-col gap-4 p-5 max-md:p-4 md:[[data-drawer]_&]:px-6 [[data-split-pane=side]_&]:px-4">
      {children}
    </div>
  )
}

/** 栏里填满余下高度的一块：编辑器、预览、日志。 */
export function PaneFill({ children }: { children: React.ReactNode }) {
  return (
    <div className="flex min-h-[280px] flex-1 flex-col px-5 pb-5 max-md:px-4 [&:first-child]:pt-5 [&>*]:min-h-0 [&>*]:flex-1">
      {children}
    </div>
  )
}

/** 执行详情的右栏：上面是所选目标的信息，下面的日志填满余下高度。 */
export function LogPane({ children }: { children: React.ReactNode }) {
  return (
    <div className="flex min-h-full flex-1 flex-col [&>*+*]:border-t [&>*:last-child]:min-h-[280px] [&>*:last-child]:flex-1">
      {children}
    </div>
  )
}

/**
 * 卡片里的分组标题，右侧可带操作。topic 是这一节在说什么，标题左边放它的图标色块；同一页的几节要写都写。
 * 间距自己带：放在间距 16 的竖排里，离上一段 32，离自己的内容 12，一眼看得出标题属于下面那段。
 */
export function SectionTitle({
  children,
  extra,
  hint,
  topic,
  id,
}: {
  children: React.ReactNode
  extra?: React.ReactNode
  /** 标题后面的一句说明，和卡片标题的副标题同一种写法；一行放不下就落到标题下面 */
  hint?: React.ReactNode
  topic?: Topic
  id?: string
}) {
  const heading = (
    <SectionHeading
      id={id}
      className={cn('text-15 font-semibold', topic && 'flex items-center gap-2.5')}
    >
      {topic && <TopicIcon topic={topic} />}
      {children}
    </SectionHeading>
  )
  return (
    <div
      data-section-title=""
      className={cn(
        '-mb-1 flex flex-wrap justify-between gap-x-4 gap-y-2 [&:not(:first-child)]:mt-4',
        // 有说明时操作和标题那一行的文字对齐，不落到两行中间
        hint ? 'items-baseline' : 'items-center',
        extra && 'min-h-8',
      )}
    >
      {hint ? (
        <div className="flex min-w-0 flex-1 basis-60 flex-wrap items-baseline gap-x-3 gap-y-0.5">
          {heading}
          <p className="min-w-0 text-13 text-muted-foreground">{hint}</p>
        </div>
      ) : (
        heading
      )}
      {extra && (
        <div className="flex flex-wrap items-center gap-2">
          <ButtonSizeContext.Provider value="sm">{extra}</ButtonSizeContext.Provider>
        </div>
      )}
    </div>
  )
}
