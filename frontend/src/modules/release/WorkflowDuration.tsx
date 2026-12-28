import { Duration } from '@/kit'
import { msg } from '@/i18n'
import { formatTime, isInstant } from '@/lib/format'
import { useDisplayTimezone } from '@/lib/format/site'

/** 运行记录与步骤的计时口径相同。窄分栏不单列开始时间时，仍能在耗时上查看。 */
export function WorkflowDuration({
  start,
  end,
  active,
}: {
  start?: string | null
  end?: string | null
  active: boolean
}) {
  const zone = useDisplayTimezone()
  if (!isInstant(start)) return <>{msg.common.empty}</>
  const value =
    end != null ? (
      isInstant(end) ? (
        <Duration seconds={(Date.parse(end) - Date.parse(start)) / 1000} />
      ) : (
        msg.common.empty
      )
    ) : active ? (
      <Duration since={start} />
    ) : (
      msg.common.empty
    )
  return <span title={formatTime(start, zone)}>{value}</span>
}
