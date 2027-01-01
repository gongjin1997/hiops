// 步骤树（DESIGN.md「步骤树」）：三级步骤始终在左侧可见，用户随时知道自己在哪、前面做完了什么、后面还有什么。
// 步骤树和每一步的状态由后端给出；这里只渲染。语义上是放在 nav 里的有序列表，当前项带 aria-current="step"。
import { useEffect, useRef, type ReactNode } from 'react'
import { Link } from '@/lib/router'
import { cn } from '@/lib/utils'
import { Tooltip } from '@/kit'
import { msg } from '@/i18n'
import s from './stepTree.module.css'

export type StepState = 'done' | 'running' | 'failed' | 'todo' | 'available'

export interface StepTreeItem {
  key: string
  label: ReactNode
  level: 1 | 2 | 3
  state: StepState
  /** 阶段右端的进度“1 / 4”，执行页里显示耗时 */
  meta?: ReactNode
  /** 要人处理的数量，写在进度前面 */
  alert?: { tone: 'error' | 'warning'; text: string }
  to?: string
  /** 未开始时悬停说明为什么不能进 */
  reason?: string
}

export function StepTree({
  items,
  active,
  label,
}: {
  items: StepTreeItem[]
  active: string
  label: string
}) {
  const ref = useRef<HTMLElement>(null)
  const from = items.findIndex((it) => it.key === active)
  let to = from
  if (from >= 0) {
    // 一级步骤带上它的子步骤，下级带上同组后面的，免得 M2、M3 压在看不见的地方
    const { level } = items[from]
    while (items[to + 1] && items[to + 1].level >= Math.max(level, 2)) to++
  }
  // 当前步骤自动滚进可见区：只滚步骤树自己的容器，不带动页面和外壳
  useEffect(() => {
    const box = ref.current
    const rows = box?.querySelectorAll('li')
    if (!box || !rows?.[from] || !rows[to]) return
    const view = box.getBoundingClientRect()
    const top = rows[from].getBoundingClientRect().top - view.top - 8
    const below = rows[to].getBoundingClientRect().bottom - view.bottom + 8
    if (top < 0) box.scrollTop += top
    else if (below > 0) box.scrollTop += Math.min(below, top)
  }, [from, to])
  return (
    <nav ref={ref} className="min-h-0 flex-1 overflow-y-auto px-0 py-2" aria-label={label}>
      <ol>
        {items.map((it, i) => {
          const on = it.key === active
          const cls = [
            s.row,
            it.level === 1 ? s.l1 : it.level === 2 ? s.l2 : s.l3,
            i === 0 ? s.first : '',
            i === items.length - 1 ? s.last : '',
            it.state === 'done'
              ? s.done
              : it.state === 'running'
                ? s.run
                : it.state === 'failed'
                  ? s.fail
                  : '',
            on ? s.on : '',
            it.state === 'todo' && !on ? s.todo : '',
          ].join(' ')
          const inner = (
            <>
              <span className={s.node} aria-hidden />
              <span className="min-w-0 truncate">{it.label}</span>
              <span className={s.meta}>
                {it.alert && (
                  <>
                    <span
                      className={cn(
                        'mr-2',
                        it.alert.tone === 'error' ? 'text-destructive' : 'text-warning',
                      )}
                    >
                      {it.alert.text}
                    </span>{' '}
                  </>
                )}
                {it.meta}
              </span>{' '}
              <span className="sr-only">{msg.common.stepState[it.state]}</span>
            </>
          )
          if (it.state === 'todo' && !on) {
            return (
              <li key={it.key}>
                <Tooltip content={it.reason ?? msg.common.stepTodoReason} side="right">
                  <span className={cls} aria-disabled="true">
                    {inner}
                  </span>
                </Tooltip>
              </li>
            )
          }
          return (
            <li key={it.key}>
              {it.to ? (
                <Link to={it.to} className={cls} aria-current={on ? 'step' : undefined}>
                  {inner}
                </Link>
              ) : (
                <span className={cls} aria-current={on ? 'step' : undefined}>
                  {inner}
                </span>
              )}
            </li>
          )
        })}
      </ol>
    </nav>
  )
}
