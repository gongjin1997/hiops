import { ChevronLeft, ChevronRight } from 'lucide-react'
import { DayPicker, type DayPickerProps } from 'react-day-picker'
import { zhCN } from 'react-day-picker/locale'
import { cn } from '@/lib/utils'
import { buttonVariants } from './button'

/** 日历，基于 react-day-picker v9，默认中文、周一开始 */
export function Calendar({
  className,
  classNames,
  showOutsideDays = true,
  ...props
}: DayPickerProps) {
  return (
    <DayPicker
      locale={zhCN}
      weekStartsOn={1}
      showOutsideDays={showOutsideDays}
      className={cn('p-3', className)}
      classNames={{
        months: 'relative flex flex-col gap-4 sm:flex-row',
        month: 'space-y-3',
        month_caption: 'flex h-8 items-center justify-center text-sm font-medium',
        caption_label: 'text-sm font-medium',
        nav: 'absolute inset-x-0 top-0 flex items-center justify-between',
        button_previous: cn(buttonVariants({ variant: 'ghost', size: 'icon-sm' }), 'z-10'),
        button_next: cn(buttonVariants({ variant: 'ghost', size: 'icon-sm' }), 'z-10'),
        month_grid: 'w-full border-collapse',
        weekdays: 'flex',
        weekday: 'w-9 text-xs font-normal text-muted-foreground',
        week: 'mt-1 flex w-full',
        day: 'relative size-9 p-0 text-center text-sm',
        day_button: cn(
          'size-9 rounded-md font-normal transition-colors hover:bg-fill focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring active:bg-fill-hover',
        ),
        selected: '[&>button]:bg-check [&>button]:text-check-foreground [&>button:hover]:bg-check',
        today: '[&>button]:font-semibold [&>button]:shadow-[inset_0_0_0_1px_hsl(var(--control))]',
        outside: 'text-disabled-foreground',
        disabled:
          'text-disabled-foreground [&>button]:cursor-not-allowed [&>button:hover]:bg-transparent',
        range_start: 'rounded-l-md bg-selected',
        range_end: 'rounded-r-md bg-selected',
        range_middle: 'bg-selected [&>button]:!bg-transparent [&>button]:!text-foreground',
        hidden: 'invisible',
        ...classNames,
      }}
      components={{
        Chevron: ({ orientation }) =>
          orientation === 'left' ? (
            <ChevronLeft className="size-4" />
          ) : (
            <ChevronRight className="size-4" />
          ),
      }}
      {...props}
    />
  )
}
