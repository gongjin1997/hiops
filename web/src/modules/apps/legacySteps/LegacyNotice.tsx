import type { TemplateStep } from '../api'
import { custom, oldKeys } from './model'
import M from './messages.json'
import { Button, Notice, useConfirm } from '@/kit'

export function LegacyNotice({
  original,
  confirmed,
  history,
  remove,
}: {
  original: TemplateStep[]
  confirmed: string[]
  history: boolean
  remove?: (keys: string[]) => void
}) {
  const confirm = useConfirm()
  const keys = oldKeys(original)
  const list = original.map(
    (step, index) =>
      custom(step) && (
        <div key={index}>
          {M.deletion} {index + 1} · {step.name} {step.key && '· ' + step.key}
        </div>
      ),
  )
  const stage = async () => {
    if (!keys?.length || !remove) return
    if (
      await confirm({
        title: M.question,
        content: (
          <div className="flex flex-col gap-2">
            {list}
            {M.detail}
          </div>
        ),
        okText: M.confirm,
        danger: true,
      })
    )
      remove(keys)
  }
  return (
    <Notice
      type="warning"
      title={M.title}
      action={
        !confirmed.length &&
        keys &&
        remove && (
          <Button variant="outline" onClick={() => void stage()}>
            {M.action}
          </Button>
        )
      }
    >
      <div className="flex flex-col gap-1">
        <div>{confirmed.length ? M.removed : M.warning}</div>
        {list}
        {!keys && <div>{M.missing}</div>}
        {history && <div>{M.historic}</div>}
      </div>
    </Notice>
  )
}
