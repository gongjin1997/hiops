import type { ScriptSummary } from '@/api/schema'
import { useState } from 'react'
import { CodeViewer, type CodeLanguage } from '@/domain/Code/Code'
import { msg } from '@/i18n'
import { Button, Drawer, Hint, Notice } from '@/kit'
import { useScriptContent } from './registry'
import L from './messages.json'

/** 将后端脚本类型映射为 CodeEditor 语言标识（仅限 shell / python）。 */
export function scriptCodeLanguage(type?: string): CodeLanguage {
  const t = (type ?? '').toLowerCase()
  if (t.includes('py')) return 'python'
  return 'shell'
}

type Props = { env: string; script: ScriptSummary; title: string }

export function ScriptContent({ env, script, title, fill }: Props & { fill?: boolean }) {
  const content = useScriptContent(env, script)
  if (content.isError)
    return (
      <Notice
        type="warning"
        action={
          <Button size="sm" variant="outline" onClick={() => void content.refetch()}>
            {msg.common.retry}
          </Button>
        }
      >
        {L.loadError}
      </Notice>
    )
  if (!content.data) return <Hint>{msg.common.loading}</Hint>
  return (
    <CodeViewer
      ariaLabel={title}
      language={scriptCodeLanguage(script.type)}
      value={content.data.replace(/\r\n?/g, '\n')}
      minHeight={fill ? 240 : 320}
      fill={fill}
    />
  )
}

export function ScriptPreview({ env, script, title }: Props) {
  const [open, setOpen] = useState(false)
  return (
    <>
      <Button variant="outline" onClick={() => setOpen(true)}>
        {msg.common.view}
      </Button>
      {open && (
        <Drawer open title={title} size={720} onClose={() => setOpen(false)}>
          <div className="flex h-full flex-col gap-3 [overflow-wrap:anywhere]">
            <strong>{script.scriptName}</strong>
            <Hint>
              {L.digest} · {script.sha256}
            </Hint>
            <ScriptContent env={env} script={script} title={title} fill />
          </div>
        </Drawer>
      )}
    </>
  )
}
