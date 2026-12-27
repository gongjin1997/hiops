import { Slot } from '@radix-ui/react-slot'
import { cva, type VariantProps } from 'class-variance-authority'
import { Loader2 } from 'lucide-react'
import * as React from 'react'
import { useDisabled } from '@/kit/controls/disabled'
import { cn } from '@/lib/utils'

export const buttonVariants = cva(
  'inline-flex shrink-0 select-none items-center justify-center gap-1.5 whitespace-nowrap rounded-md text-sm font-medium transition-[color,background-color,border-color,box-shadow,transform] duration-150 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/50 focus-visible:ring-offset-1 focus-visible:ring-offset-background active:scale-[0.98] disabled:pointer-events-none disabled:opacity-50 [&_svg]:pointer-events-none [&_svg]:size-4 [&_svg]:shrink-0',
  {
    variants: {
      variant: {
        // 不可用的主按钮变成中性灰，而不是半透明的橙色（那样像“正在加载”或“颜色出错”）
        default:
          'bg-primary text-primary-foreground hover:bg-primary-hover disabled:bg-foreground/[0.07] disabled:text-foreground/35 disabled:opacity-100',
        secondary: 'bg-foreground/[0.05] text-foreground hover:bg-foreground/[0.09]',
        outline:
          'border border-input bg-card text-foreground hover:border-border-strong hover:bg-accent disabled:border-border disabled:text-foreground/35 disabled:opacity-100',
        ghost: 'text-foreground/85 hover:bg-accent hover:text-foreground',
        /** 表格行内操作等次要动作：默认灰色文字，悬停才显出来 */
        quiet: 'text-muted-foreground hover:bg-accent hover:text-foreground',
        soft: 'bg-secondary text-secondary-foreground hover:bg-accent',
        destructive:
          'bg-destructive text-destructive-foreground hover:bg-destructive-hover disabled:bg-foreground/[0.07] disabled:text-foreground/35 disabled:opacity-100',
        'destructive-outline':
          'border border-destructive/40 bg-card text-destructive hover:bg-destructive-soft',
        /** 新增一项：虚线框，放在列表末尾 */
        dashed:
          'border border-dashed border-border-strong bg-transparent text-foreground/85 hover:border-foreground/40 hover:bg-accent/60 disabled:text-foreground/35 disabled:opacity-100',
        /** 句子里、表格里的文字按钮：细下划线，悬停加深 */
        link: 'text-foreground underline decoration-foreground/30 underline-offset-4 hover:decoration-foreground',
        'link-destructive':
          'text-destructive underline decoration-destructive/30 underline-offset-4 hover:decoration-destructive',
      },
      size: {
        default: 'h-9 px-3.5',
        sm: 'h-8 px-2.5 text-13',
        xs: 'h-7 gap-1 rounded px-2 text-xs [&_svg]:size-3.5',
        /** 表格行内的文字按钮（编辑、日志、重试…），和 quiet 搭配 */
        row: 'h-7 gap-1 rounded px-2 text-13 font-normal [&_svg]:size-3.5',
        lg: 'h-10 px-5',
        icon: 'size-9',
        'icon-sm': 'size-8',
        'icon-xs': 'size-7 rounded [&_svg]:size-3.5',
      },
    },
    compoundVariants: [
      { variant: ['link', 'link-destructive'], className: 'h-auto gap-1 px-0 font-normal' },
    ],
    defaultVariants: { variant: 'default', size: 'default' },
  },
)

export interface ButtonProps
  extends React.ButtonHTMLAttributes<HTMLButtonElement>, VariantProps<typeof buttonVariants> {
  asChild?: boolean
  /** 加载中：显示转圈，不能再点 */
  loading?: boolean
}

/**
 * 按钮尺寸由位置决定（DESIGN.md「按钮」）：卡片头、分区标题、提示条、小卡片的空态里统一用小号，由底座给，
 * 页面不写 size；写了的以写的为准。盖层里重新从默认尺寸开始。
 */
export const ButtonSizeContext = React.createContext<ButtonProps['size']>(undefined)

export const Button = React.forwardRef<HTMLButtonElement, ButtonProps>(
  (
    {
      className,
      variant,
      size: ownSize,
      asChild = false,
      loading,
      disabled: ownDisabled,
      children,
      type,
      ...props
    },
    ref,
  ) => {
    // 放在提交中的表单里时跟着一起不可用；自己写了 disabled 的以自己为准
    const disabled = useDisabled(ownDisabled)
    const placed = React.useContext(ButtonSizeContext)
    const size = ownSize ?? placed
    const Comp = asChild ? Slot : 'button'
    return (
      <Comp
        ref={ref}
        // 加载中不能再点，但保持原来的颜色，只是多一个转圈，避免看起来像“不可用”
        className={cn(
          buttonVariants({ variant, size }),
          // 加载中：转圈顶替按钮自己的图标，宽度不跳；颜色保持原样
          loading && '[&>svg:not(.animate-spin)]:hidden',
          loading &&
            !disabled &&
            (variant === 'default' || variant == null
              ? 'disabled:bg-primary disabled:text-primary-foreground disabled:opacity-85'
              : variant === 'destructive'
                ? 'disabled:bg-destructive disabled:text-destructive-foreground disabled:opacity-85'
                : 'disabled:opacity-80'),
          className,
        )}
        disabled={disabled || loading}
        aria-busy={loading || undefined}
        type={asChild ? undefined : (type ?? 'button')}
        {...props}
      >
        {asChild ? (
          children
        ) : (
          <>
            {loading && <Loader2 className="animate-spin" />}
            {children}
          </>
        )}
      </Comp>
    )
  },
)
Button.displayName = 'Button'
