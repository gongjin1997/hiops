import type { ScriptSummary } from '@/api/schema'
import { useState } from 'react'
import { CodeViewer } from '@/domain/Code/Code'
import { msg } from '@/i18n'
import { Button, Drawer, Hint, Notice } from '@/kit'
import { formatBytes } from '@/lib/format'
import { autoPreview } from '@/lib/transfer/text'
import { scriptDownload, useScriptContent } from './registry'
import L from './messages.json'

/** 将后端脚本类型映射为 CodeEditor 语言标识（仅限 shell / python）。 */
export function scriptCodeLanguage(type?: string): 'shell' | 'python' {
  const t = (type ?? '').toLowerCase()
  if (t.includes('py')) return 'python'
  return 'shell'
}

type Props = { env: string; script: ScriptSummary; title: string }

export function FileActions({
  env,
  script,
  load,
  disabled,
}: {
  env: string
  script: ScriptSummary
  load: () => void
  disabled: boolean
}) {
  return (
    <div className="flex flex-wrap items-center gap-2">
      <Hint>{formatBytes(script.sizeBytes)}</Hint>
      <Button size="sm" variant="outline" asChild>
        <a href={scriptDownload(env, script)} download>
          {L.download}
        </a>
      </Button>
      <Button size="sm" variant="outline" disabled={disabled} onClick={load}>
        {L.load}
      </Button>
    </div>
  )
}
export function ScriptContent({ env, script, title, fill }: Props & { fill?: boolean }) {
  const content = useScriptContent(env, script, autoPreview(script))
  if (!content.data && !autoPreview(script))
    return (
      <>
        <Hint>{L.deferred}</Hint>
        <FileActions
          env={env}
          script={script}
          load={() => void content.refetch()}
          disabled={content.isFetching}
        />
        {content.isFetching && <Hint>{msg.common.loading}</Hint>}
        {content.isError && <Notice type="warning">{L.loadError}</Notice>}
      </>
    )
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
