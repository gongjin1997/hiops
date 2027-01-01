import { Button, Hint } from '@/kit'
import type { Progress } from '@/lib/transfer/upload'
import t from '@/lib/transfer/messages.json'

export function TransferProgress({ value, pause }: { value?: Progress; pause: () => void }) {
  if (!value || (value.phase === 'upload' && value.percent === 100)) return null
  return (
    <div role="status" className="flex items-center gap-2">
      <Hint>
        {t[value.phase]} {value.percent}%
      </Hint>
      <Button size="sm" variant="outline" onClick={pause}>
        {t.cancel}
      </Button>
    </div>
  )
}
