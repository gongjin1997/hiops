import { CalendarDays } from 'lucide-react'
import * as React from 'react'
import { Button } from '@/components/ui/button'
import { Calendar } from '@/components/ui/calendar'
import { Input } from '@/components/ui/input'
import { Popover, PopoverAnchor, PopoverContent } from '@/components/ui/popover'
import { msg } from '@/i18n'

/* 日期时间一律用现场时区的“YYYY-MM-DD HH:mm:ss”文字表示，换算成时刻由页面做。 */

const two = (n: number) => String(n).padStart(2, '0')
const dayText = (d: Date) => `${d.getFullYear()}-${two(d.getMonth() + 1)}-${two(d.getDate())}`

/** 认得的写法：2026-01-31、2026/1/31 8:05、2026-01-31T08:05:09；不存在的日期返回 undefined。 */
export function parseDateTime(text: string, fallbackTime = '00:00:00'): string | undefined {
  const m =
    /^\s*(\d{4})[-/.](\d{1,2})[-/.](\d{1,2})(?:[T\s]+(\d{1,2}):(\d{1,2})(?::(\d{1,2}))?)?\s*$/.exec(
      text,
    )
  if (!m) return undefined
  const [y, mo, d] = [Number(m[1]), Number(m[2]), Number(m[3])]
  const date = new Date(y, mo - 1, d)
  if (date.getMonth() !== mo - 1 || date.getDate() !== d) return undefined
  if (m[4] === undefined) return `${dayText(date)} ${fallbackTime}`
  const [h, mi, s] = [Number(m[4]), Number(m[5]), Number(m[6] ?? 0)]
  if (h > 23 || mi > 59 || s > 59) return undefined
  return `${dayText(date)} ${two(h)}:${two(mi)}:${two(s)}`
}
const parseTime = (text: string) => {
  const m = /^\s*(\d{1,2}):(\d{1,2})(?::(\d{1,2}))?\s*$/.exec(text)
  if (!m || Number(m[1]) > 23 || Number(m[2]) > 59 || Number(m[3] ?? 0) > 59) return undefined
  return `${two(Number(m[1]))}:${two(Number(m[2]))}:${two(Number(m[3] ?? 0))}`
}
const dateOf = (value: string | undefined | null) => {
  const day = value && parseDateTime(value)
  return day
    ? new Date(Number(day.slice(0, 4)), Number(day.slice(5, 7)) - 1, Number(day.slice(8, 10)))
    : undefined
}

function TimeText({
  value: full,
  onChange,
  label,
  minutes,
}: {
  value: string
  onChange: (v: string) => void
  label: string
  minutes?: boolean
}) {
  const value = minutes ? full.slice(0, 5) : full
  const [text, setText] = React.useState(value)
  React.useEffect(() => setText(value), [value])
  const commit = () => {
    const next = parseTime(text)
    if (next) onChange(next)
    setText(next ? (minutes ? next.slice(0, 5) : next) : value)
  }
  return (
    <Input
      size="sm"
      className="w-24 text-center tabular-nums"
      aria-label={label}
      value={text}
      onChange={(e) => setText(e.target.value)}
      onBlur={commit}
      onEnter={commit}
    />
  )
}

export interface DateTimePickerProps {
  /** YYYY-MM-DD HH:mm:ss */
  value?: string | null
  onChange?: (value: string | undefined) => void
  placeholder?: string
  /** 能选的最早、最晚日期（YYYY-MM-DD） */
  min?: string
  max?: string
  /** 只到分钟（计划时间）；值仍是完整的秒，秒固定为 00 */
  minutes?: boolean
  disabled?: boolean
  id?: string
  className?: string
  'aria-label'?: string
  'aria-invalid'?: boolean
  'aria-describedby'?: string
}

/** 日期时间：可以直接输入，也可以点开日历选。 */
export const DateTimePicker = React.forwardRef<HTMLInputElement, DateTimePickerProps>(
  ({ value, onChange, placeholder, min, max, minutes, className, ...rest }, ref) => {
    const [open, setOpen] = React.useState(false)
    const show = (v: string | null | undefined) => (minutes ? (v ?? '').slice(0, 16) : (v ?? ''))
    const [text, setText] = React.useState(show(value))
    React.useEffect(
      () => setText(minutes ? (value ?? '').slice(0, 16) : (value ?? '')),
      [value, minutes],
    )
    const inRange = (v: string) =>
      (!min || v.slice(0, 10) >= min) && (!max || v.slice(0, 10) <= max)
    const commit = () => {
      if (!text.trim()) {
        if (value) onChange?.(undefined)
        return
      }
      const next = parseDateTime(text)
      if (next && inRange(next)) {
        if (next !== value) onChange?.(next)
        setText(show(next))
      } else setText(show(value))
    }
    const selected = dateOf(value)
    return (
      <Popover open={open} onOpenChange={setOpen}>
        <PopoverAnchor asChild>
          <div className={className}>
            <Input
              {...rest}
              ref={ref}
              role="combobox"
              aria-haspopup="dialog"
              aria-expanded={open}
              className="tabular-nums"
              leading={<CalendarDays aria-hidden />}
              clearable
              value={text}
              placeholder={placeholder ?? (minutes ? 'YYYY-MM-DD HH:mm' : 'YYYY-MM-DD HH:mm:ss')}
              onChange={(e) => {
                setText(e.target.value)
                if (!e.target.value) onChange?.(undefined)
              }}
              onClick={() => setOpen(true)}
              onKeyDown={(e) => {
                if (e.key === 'ArrowDown') {
                  e.preventDefault()
                  setOpen(true)
                }
              }}
              onEnter={(e) => {
                e.preventDefault()
                commit()
                setOpen(false)
              }}
              onBlur={commit}
            />
          </div>
        </PopoverAnchor>
        <PopoverContent
          align="start"
          className="w-auto p-0"
          onOpenAutoFocus={(e) => e.preventDefault()}
          onInteractOutside={(e) => {
            // 点输入框自己不算点外面
            if (
              (e.target as HTMLElement)
                .closest('[role="combobox"]')
                ?.getAttribute('aria-expanded') === 'true'
            )
              e.preventDefault()
          }}
        >
          <Calendar
            mode="single"
            selected={selected}
            defaultMonth={selected}
            disabled={[
              ...(min ? [{ before: dateOf(min) as Date }] : []),
              ...(max ? [{ after: dateOf(max) as Date }] : []),
            ]}
            onSelect={(d) => d && onChange?.(`${dayText(d)} ${value?.slice(11) || '00:00:00'}`)}
          />
          <div className="flex items-center justify-between gap-2 border-t px-3 py-2">
            <TimeText
              label={msg.common.time}
              minutes={minutes}
              value={value?.slice(11) || '00:00:00'}
              onChange={(t) => value && onChange?.(`${value.slice(0, 10)} ${t}`)}
            />
            <Button size="sm" onClick={() => setOpen(false)}>
              {msg.common.ok}
            </Button>
          </div>
        </PopoverContent>
      </Popover>
    )
  },
)
DateTimePicker.displayName = 'DateTimePicker'

/** 起止范围的面板：点两次日历选起止日期，时间可以改到秒。放进弹层里用。 */
export function DateTimeRange({
  from,
  to,
  max,
  onSubmit,
  onCancel,
}: {
  from?: string
  to?: string
  max?: string
  onSubmit: (v: { from?: string; to?: string }) => void
  onCancel: () => void
}) {
  const T = msg.common.range
  const [days, setDays] = React.useState<{ from?: Date; to?: Date }>({
    from: dateOf(from),
    to: dateOf(to),
  })
  const [start, setStart] = React.useState(from?.slice(11) || '00:00:00')
  const [end, setEnd] = React.useState(to?.slice(11) || '23:59:59')
  const a = days.from && `${dayText(days.from)} ${start}`
  const b = days.to && `${dayText(days.to)} ${end}`
  const reversed = !!a && !!b && a > b
  return (
    <div role="group" aria-label={T.custom}>
      <Calendar
        mode="range"
        selected={{ from: days.from, to: days.to }}
        defaultMonth={days.from ?? days.to}
        // “今天”按现场时区，不按浏览器时区
        today={dateOf(max)}
        disabled={max ? { after: dateOf(max) as Date } : undefined}
        onSelect={(r) => setDays({ from: r?.from, to: r?.to })}
      />
      <div className="space-y-2 border-t px-3 py-2.5 text-13">
        {(
          [
            [T.from, days.from, start, setStart],
            [T.to, days.to, end, setEnd],
          ] as const
        ).map(([label, day, time, set]) => (
          <div key={label} className="flex items-center gap-2">
            <span className="w-8 text-muted-foreground">{label}</span>
            <span className="flex-1 tabular-nums">{day ? dayText(day) : msg.common.empty}</span>
            <TimeText label={`${label}${msg.common.time}`} value={time} onChange={set} />
          </div>
        ))}
        {reversed && (
          <p role="alert" className="text-destructive">
            {T.reversed}
          </p>
        )}
        <div className="flex justify-end gap-2 pt-1">
          <Button variant="outline" size="sm" onClick={onCancel}>
            {msg.common.cancel}
          </Button>
          <Button
            size="sm"
            disabled={reversed || (!a && !b)}
            onClick={() => onSubmit({ from: a, to: b })}
          >
            {msg.common.ok}
          </Button>
        </div>
      </div>
    </div>
  )
}
