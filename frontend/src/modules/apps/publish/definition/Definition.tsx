import { useState } from 'react'
import example from '../../../../../../docs/examples/foundation.yaml?raw'
import type { definitionText, parseDefinition } from './spec'
import type { FlowTemplateSpec } from '@/api/schema'
import { CodeEditor } from '@/domain/Code/Code'
import { Button, FileButton, FormModal, Hint, toast } from '@/kit'
import { saveFile } from '@/lib/download'
import L from './messages.json'

type Props = { spec: FlowTemplateSpec; fixed?: boolean; apply?: (spec: FlowTemplateSpec) => void }
type Draft = {
  text: string
  initial: string
  parse: typeof parseDefinition
  render: typeof definitionText
}

function download(text: string, format: 'yaml' | 'json') {
  saveFile(text, 'workflow.' + format, format === 'yaml' ? 'application/yaml' : 'application/json')
}

export function Definition({ spec, fixed, apply }: Props) {
  const [draft, setDraft] = useState<Draft>()
  const [problem, setProblem] = useState<string>()
  const [busy, setBusy] = useState(false)
  async function open() {
    setBusy(true)
    try {
      const { definitionText: render, parseDefinition: parse } = await import('./spec')
      const text = render(spec)
      if (!apply) return download(text, 'yaml')
      setProblem(undefined)
      setDraft({ initial: text, text, parse, render })
    } catch {
      void toast.error(L.load)
    } finally {
      setBusy(false)
    }
  }
  function edit(text: string) {
    setProblem(undefined)
    setDraft((d) => d && { ...d, text })
  }
  async function read(file: File) {
    setBusy(true)
    try {
      edit(new TextDecoder('utf-8', { fatal: true }).decode(await file.arrayBuffer()))
    } catch {
      setProblem(L.file)
    } finally {
      setBusy(false)
    }
  }
  function accept(format?: 'yaml' | 'json') {
    if (!draft || busy || !apply) return
    try {
      const next = draft.parse(draft.text, fixed ? spec.name : undefined)
      if (format) {
        download(draft.render(next, format), format)
        return
      }
      apply(next)
      setDraft(undefined)
    } catch (e) {
      setProblem(e instanceof Error && !(e instanceof RangeError) ? e.message : L.invalid)
    }
  }
  return (
    <>
      <Button variant="outline" size="sm" onClick={() => void open()} disabled={busy}>
        {apply ? L.open : L.download}
      </Button>
      {draft && (
        <FormModal
          open
          width={800}
          title={L.title}
          dirty={draft.text !== draft.initial}
          onClose={() => setDraft(undefined)}
          submitting={busy}
          submitText={L.apply}
          onSubmit={() => accept()}
          error={problem}
        >
          <div className="flex flex-col gap-3">
            <Hint>{L.hint}</Hint>
            <div className="flex flex-wrap gap-2">
              <FileButton
                variant="outline"
                size="sm"
                accept=".yaml,.yml,.json"
                onPick={(f) => void read(f)}
              >
                {L.import}
              </FileButton>
              {!fixed && (
                <Button
                  variant="outline"
                  size="sm"
                  onClick={() => saveFile(example, 'foundation.yaml', 'application/yaml')}
                >
                  {L.example}
                </Button>
              )}
              <Button variant="outline" size="sm" onClick={() => accept('yaml')}>
                {L.download}
              </Button>
              <Button variant="outline" size="sm" onClick={() => accept('json')}>
                {L.json}
              </Button>
            </div>
            <CodeEditor
              value={draft.text}
              language={draft.text.trimStart().startsWith('{') ? 'json' : 'yaml'}
              ariaLabel={L.text}
              readOnly={busy}
              onChange={edit}
            />
          </div>
        </FormModal>
      )}
    </>
  )
}
