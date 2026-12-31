import { msg } from '@/i18n'
import { Hint } from '@/kit'
import { cn } from '@/lib/utils'

/** 服务和目标合在一列：目标用辅助色跟在服务名后面（DESIGN.md「表格」），给“说明”留出宽度 */
export function ServiceTarget({ service, target }: { service?: string; target?: string }) {
  const full = [service, target].filter(Boolean).join(' ')
  if (!full) return msg.common.empty
  return (
    <span className="flex min-w-0 items-baseline gap-1" title={full}>
      {service && <span className="truncate">{service}</span>}
      {target && (
        // 同服务往往只在节点末几位有区别，超长时保留后缀。文本本身仍从左向右读。
        <Hint className={cn('truncate [direction:rtl]', service && 'max-w-[60%] shrink-0')}>
          <bdi dir="ltr">{target}</bdi>
        </Hint>
      )}
    </span>
  )
}

/** 对这个服务做什么。旁边已经有带颜色的状态列，动作只写文字，不变的退成灰字 */
export function PlanAction({ action, children }: { action?: string; children: React.ReactNode }) {
  return <span className={cn(action === 'skip' && 'text-muted-foreground')}>{children}</span>
}
