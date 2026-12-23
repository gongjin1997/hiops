// 步骤树（DESIGN.md 5.17）：三级步骤始终在左侧可见，用户随时知道自己在哪、前面做完了什么、后面还有什么。
// 步骤树和每一步的状态由后端给出；这里只渲染。语义上是放在 nav 里的有序列表，当前项带 aria-current="step"。
import { useEffect, useRef, type ReactNode } from 'react'
import { Link } from '@/lib/router'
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
  // 当前步骤自动滚进可见区：只滚步骤树自己的容器，不带动页面和外壳
  useEffect(() => {
    const box = ref.current
    const el = box?.querySelector<HTMLElement>('[aria-current="step"]')
    if (!box || !el) return
    const top = el.offsetTop - box.offsetTop
    if (top < box.scrollTop) box.scrollTop = top - 8
    else if (top + el.offsetHeight > box.scrollTop + box.clientHeight)
      box.scrollTop = top + el.offsetHeight - box.clientHeight + 8
  }, [active])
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
              {it.meta !== undefined && <span className={s.meta}>{it.meta}</span>}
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
