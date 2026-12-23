import { useState, type ReactNode } from 'react'
import { confirm } from '@/components/common/confirm'
import { Alert } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { usePermission } from '@/hooks/use-permission'
import { runApi } from '@/modules/runs/api'
import type { InstallDetail, Task } from '@/types/api'
import { installApi } from './api'
import { InstallLinks } from './install-info'
import { settled } from './state'
import { useDo } from './use-do'

const reasons = (tasks: Task[]) => [...new Set(tasks.map((t) => t.error))].join('\n')
const Reason = ({ tasks }: { tasks: Task[] }) => (
  <div className="max-h-32 overflow-auto whitespace-pre-wrap break-words">{reasons(tasks)}</div>
)
const Choices = ({ children }: { children: ReactNode }) => (
  <div className="flex flex-wrap gap-2 pt-2">{children}</div>
)

/** 要人处理的事：没做完的、检查没过的、设置过时的，每条都带着能点的下一步 */
export function Notices({ d }: { d: InstallDetail }) {
  const start = useDo()
  const operator = usePermission('operate')
  const [busy, setBusy] = useState('')
  const run = d.run
  const button = (key: string, text: string, f: () => Promise<unknown>, primary = false) =>
    operator && (
      <Button
        key={key}
        size="sm"
        variant={primary ? 'default' : 'outline'}
        loading={busy === key}
        disabled={!!busy && busy !== key}
        onClick={() => {
          setBusy(key)
          void start(f).finally(() => setBusy(''))
        }}
      >
        {text}
      </Button>
    )
  const redo = (version: string) => () => installApi.change(d.id, { version, base: d.last })
  // 重试只做没做成的那一步；前面的步骤也要重来（服务起来又退了、手工改过机器）时用这个
  const again = (step: number) =>
    step > 0 && run.action !== 'uninstall' && button('again', '从头再做', redo(run.version))
  const back =
    d.canBack &&
    button('back', d.version === run.version ? '改回原来的设置' : `回到 ${d.version}`, () =>
      installApi.change(d.id, { back: true, base: d.last }),
    )
  const list: ReactNode[] = []

  const away =
    d.status === 'offline'
      ? d.roles
          .flatMap((r) => r.hosts)
          .filter((h) => !h.online)
          .map((h) => h.name)
      : []
  if (away.length)
    list.push(
      <Alert key="away" tone="warning">
        {[...new Set(away)].join('、')}{' '}
        离线，上面的服务现在好不好不知道。先让机器恢复连接；回不来的话，点“改设置”换一台，或者去掉它。
      </Alert>,
    )

  const failed = (run.tasks ?? []).filter((t) => t.status === 'failed')
  if (run.status === 'failed' && run.action === 'check') {
    const steps = run.steps
      .map((x, i) => ({ name: x.name, tasks: failed.filter((t) => t.step === i) }))
      .filter((x) => x.tasks.length)
    list.push(
      <Alert key="check" tone="danger">
        {steps.map((x) => (
          <div key={x.name}>
            <b className="font-medium">
              “{x.name}”在 {x.tasks.map((t) => t.hostName).join('、')} 上没过
            </b>
            <Reason tasks={x.tasks} />
          </div>
        ))}
        {operator && !away.length && (
          <Choices>
            {button('check', '重新检查', () => installApi.check(d.id), true)}
            {again(1)}
          </Choices>
        )}
      </Alert>,
    )
  } else if (run.status === 'failed' && failed.length) {
    const step = run.steps[failed[0]!.step]!.name
    list.push(
      <Alert
        key="failed"
        tone="danger"
        title={`“${step}”在 ${failed.map((t) => t.hostName).join('、')} 上没做成`}
      >
        <Reason tasks={failed} />
        {operator && (
          <Choices>
            {button('retry', '重试', () => runApi.retry(run.id), true)}
            {again(failed[0]!.step)}
            {back}
            <Button
              size="sm"
              variant="outline"
              disabled={!!busy}
              onClick={() =>
                void confirm({
                  title: `跳过“${step}”？`,
                  description: '当它已经做好了，接着做后面的。只在你已经手工处理好时用。',
                  confirmText: '跳过',
                  onConfirm: async () => {
                    await start(() => runApi.skip(run.id))
                  },
                })
              }
            >
              跳过
            </Button>
          </Choices>
        )}
      </Alert>,
    )
  }
  if (run.status === 'stopped' && run.action !== 'check') {
    const step = Math.max(0, ...(run.tasks ?? []).filter((t) => t.startedAt).map((t) => t.step))
    list.push(
      <Alert
        key="stopped"
        tone="warning"
        title="停在半路，没有做完"
        action={
          <div className="flex gap-2">
            {back}
            {again(step)}
            {button('retry', '接着做', () => runApi.retry(run.id), true)}
          </div>
        }
      />,
    )
  }

  if (settled(d.status) || d.status === 'unhealthy')
    for (const x of d.sources.filter((s) => s.changed.length))
      list.push(
        <Alert key={x.id} tone="warning" action={button('refresh', '更新', redo(d.version), true)}>
          “{x.name}”改过，这里的{x.changed.join('、')}还是旧的
        </Alert>,
      )
  const late = d.status === 'running' ? [] : d.usedBy.filter((x) => x.outdated)
  if (late.length)
    list.push(
      <Alert key="late" tone="warning">
        改过以后，用到它的 <InstallLinks items={late} /> 还是旧的设置，点进去更新
      </Alert>,
    )
  return list.length > 0 && <div className="shrink-0 space-y-2">{list}</div>
}
