import * as React from 'react'
import { Popover, PopoverAnchor, PopoverContent } from '@/components/ui/popover'
import { msg } from '@/i18n'
import { useSiteTimezone } from '@/lib/auth'
import { EMPTY, formatDate, formatTime } from '@/lib/format'
import {
  calendarDay,
  dateLabel,
  DEFAULT_SITE_TIMEZONE,
  executionBoundary,
  siteBoundary,
  siteTimezone,
  wallTime,
  zoneId,
} from '@/lib/format/calendar'
import { currentSiteTimezone } from '@/lib/format/site'
import { DateTimeRange } from '../controls/date-time'
import { Select } from '../select/select'

/* 时间筛选：几个快捷项加“自定义范围”。默认近 7 天；起止按现场时区换算，查历史时不能选未来。 */

export type RangeKey = 'today' | '7d' | '30d' | '90d' | 'custom' | 'all'

function resolveZone(zone?: string): string {
  const tz = siteTimezone(zone)
  return zoneId(tz) ? tz : DEFAULT_SITE_TIMEZONE
}

function shortDate(value: string | undefined, zone: string): string | undefined {
  const raw = value?.trim()
  if (!raw) return undefined
  const day = dateLabel.test(raw) ? calendarDay(raw) : formatDate(raw, zone)
  return day && day.length === 10 ? day.slice(5) : undefined
}

/** 地址里的起止（日期或时刻）换成现场时区的“YYYY-MM-DD HH:mm:ss”。 */
function wallText(value: string | undefined, zone: string, end: boolean): string | undefined {
  const raw = value?.trim()
  if (!raw) return undefined
  if (dateLabel.test(raw)) {
    const day = calendarDay(raw)
    return day ? `${day} ${end ? '23:59:59' : '00:00:00'}` : undefined
  }
  const full = formatTime(raw, zone)
  return full === EMPTY ? undefined : full
}

/**
 * 把快捷项或自定义范围换算成接口用的起止时间（RFC 3339）。
 * 只在发请求时调用；不要放进查询键，否则“近 7 天”的起点每次渲染都变，会反复请求。
 */
export function rangeToQuery(
  range: string | undefined,
  from?: string,
  to?: string,
  fallback: RangeKey = '7d',
  zone: string = currentSiteTimezone(),
  now: Date = new Date(),
): { from?: string; to?: string } {
  const effective = (!range && (from || to) ? 'custom' : range || fallback) as RangeKey
  const tz = resolveZone(zone)
  const ago = (days: number) => ({
    from: new Date(now.getTime() - days * 86_400_000).toISOString(),
  })
  switch (effective) {
    case 'today':
      return { from: executionBoundary(wallTime(now.getTime(), tz).slice(0, 10), tz, false) }
    case '7d':
      return ago(7)
    case '30d':
      return ago(30)
    case '90d':
      return ago(90)
    case 'custom':
      return { from: siteBoundary(from, tz, false), to: siteBoundary(to, tz, true) }
    default:
      return {}
  }
}

export function TimeRangeFilter({
  range,
  from,
  to,
  onChange,
  allowAll,
  defaultRange = '7d',
  timezone,
  width = 148,
}: {
  range: string | undefined
  from?: string
  to?: string
  onChange: (v: { range?: string; from?: string; to?: string }) => void
  allowAll?: boolean
  defaultRange?: RangeKey
  timezone?: string
  width?: number
}) {
  const T = msg.common.range
  const siteZone = useSiteTimezone()
  const zone = resolveZone(timezone ?? siteZone)
  const [picking, setPicking] = React.useState(false)
  const value = (!range && (from || to) ? 'custom' : range || defaultRange) as RangeKey
  const a = shortDate(from, zone)
  const b = shortDate(to, zone)
  const options = [
    { value: 'today', label: T.today },
    { value: '7d', label: T.d7 },
    { value: '30d', label: T.d30 },
    { value: '90d', label: T.d90 },
    ...(allowAll ? [{ value: 'all', label: T.all }] : []),
    {
      value: 'custom',
      label:
        value === 'custom' && (a || b)
          ? T.customValue(a ?? msg.common.empty, b ?? T.now)
          : T.custom,
    },
  ]
  return (
    <Popover open={picking} onOpenChange={setPicking}>
      <PopoverAnchor asChild>
        <div
          className="shrink-0"
          style={{ width: value === 'custom' && (a || b) ? Math.max(width, 200) : width }}
        >
          <Select
            size="sm"
            aria-label={T.label}
            searchable={false}
            value={value}
            options={options}
            renderValue={(o) => (
              <>
                <span className="text-muted-foreground">{T.label + msg.common.colon}</span>
                {o.label}
              </>
            )}
            // 选同一项也会触发：已经是自定义时再点一次可以改范围
            onSelect={(v) => {
              if (v === 'custom') setPicking(true)
              else
                onChange({
                  range: v === defaultRange ? undefined : v,
                  from: undefined,
                  to: undefined,
                })
            }}
          />
        </div>
      </PopoverAnchor>
      <PopoverContent align="start" className="w-auto p-0">
        <DateTimeRange
          from={wallText(from, zone, false)}
          to={wallText(to, zone, true)}
          max={formatDate(new Date(), zone)}
          onCancel={() => setPicking(false)}
          onSubmit={(v) => {
            setPicking(false)
            onChange({
              range: 'custom',
              from: v.from ? siteBoundary(v.from, zone, false) : undefined,
              to: v.to ? siteBoundary(v.to, zone, true) : undefined,
            })
          }}
        />
      </PopoverContent>
    </Popover>
  )
}
