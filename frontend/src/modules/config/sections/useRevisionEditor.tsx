import { useState, type ReactNode } from 'react'
import type { QueryKey } from '@tanstack/react-query'
import { CodeEditor, DiffViewer, type CodeLanguage } from '@/domain/Code/Code'
import { msg } from '@/i18n'
import { Button, FormModal, Notice, useCloseGuard, useUnsavedGuard } from '@/kit'
import { useAction, errorText } from '@/lib/query/action'
import { isApiError } from '@/lib/request/errors'
import { containsMask } from '../util'

const F = msg.config.files

interface Revision {
  id: string
  label: string
  content: string
}

interface Options<T extends Revision> {
  current?: T
  name: string
  language: CodeLanguage
  editable: boolean
  manifest?: boolean
  invalidate: readonly QueryKey[]
  save: (base: T, content: string) => Promise<string>
  onSaved: () => void
  error: unknown
  progress?: ReactNode
  retry: () => void
}

// 两页共用保存、差异核对、键盘快捷键和离开保护。编辑期间保留起始修订，后台刷新不能换掉草稿的基准。
export function useRevisionEditor<T extends Revision>({
  current,
  name,
  language,
  editable,
  manifest,
  invalidate,
  save,
  onSaved,
  error,
  retry,
  progress,
}: Options<T>) {
  const [base, setBase] = useState<T>()
  const [draft, setDraft] = useState('')
  const [review, setReview] = useState<'save' | 'compare'>()
  const dirty = !!base && draft !== base.content
  useUnsavedGuard(dirty)
  const reset = () => {
    setReview(undefined)
    setBase(undefined)
    setDraft('')
  }
  const write = useAction(
    ({ source, content }: { source: T; content: string }) => save(source, content),
    {
      invalidate,
      errorToast: false,
      success: (label) => label,
      onSuccess: () => {
        reset()
        onSaved()
      },
    },
  )
  const cancel = useCloseGuard(dirty, () => {
    reset()
    write.reset()
  })
  const changed = !!base && base.id !== current?.id
  const conflict = changed || (isApiError(write.error) && write.error.status === 409)
  const masked = manifest && containsMask(draft)
  const canReview =
    dirty && !error && !conflict && !write.isPending && !masked && (!manifest || !!draft.trim())
  const startReview = () => {
    if (canReview) setReview('save')
  }
  const compare = review === 'compare'
  const before = (compare ? current : base)?.content ?? ''
  const hidden = manifest && (before.includes('Secret') || draft.includes('Secret'))
  const close = () => setReview(undefined)
  const submit = () => {
    if (compare) return close()
    if (base && canReview)
      write.mutate(
        { source: base, content: draft },
        {
          onError: (e) => {
            if (isApiError(e) && e.status === 409) close()
          },
        },
      )
  }
  const start = (source: T, content: string) => {
    write.reset()
    close()
    setDraft(content)
    setBase(source)
  }
  const actions = base ? (
    <>
      <Button variant="outline" disabled={write.isPending} onClick={() => void cancel()}>
        {F.cancelEdit}
      </Button>
      <Button title={!dirty ? F.noChange : undefined} disabled={!canReview} onClick={startReview}>
        {F.save}
      </Button>
    </>
  ) : (
    editable &&
    current && (
      <Button variant="outline" disabled={!!error} onClick={() => start(current, current.content)}>
        {F.edit}
      </Button>
    )
  )
  const notice = (
    <>
      {masked && <Notice type="warning">{F.manifests.reenter}</Notice>}
      {error ? (
        <Notice
          type="error"
          action={
            <Button variant="outline" onClick={retry}>
              {msg.common.retry}
            </Button>
          }
        >
          {errorText(error)}
        </Notice>
      ) : (
        conflict &&
        !write.isPending && (
          <Notice
            type="warning"
            action={
              changed && current ? (
                <div className="flex flex-wrap items-center gap-2">
                  <Button variant="outline" onClick={() => setReview('compare')}>
                    {F.compareLatest}
                  </Button>
                  <Button variant="outline" onClick={() => start(current, draft)}>
                    {F.rebaseLatest(current.label)}
                  </Button>
                </div>
              ) : (
                <Button variant="outline" onClick={retry}>
                  {F.retryLatest}
                </Button>
              )
            }
          >
            {changed && current && base
              ? F.conflictWithLatest(base.label, current.label)
              : F.conflict}
          </Notice>
        )
      )}
    </>
  )
  const editor = base && (
    <CodeEditor
      value={draft}
      onChange={setDraft}
      language={language}
      ariaLabel={name}
      fill
      onSave={startReview}
    />
  )
  const modal = (
    <FormModal
      open={
        !!base &&
        !error &&
        (compare ? !!current : review === 'save' && (!conflict || write.isPending))
      }
      title={compare && current ? F.compareLatestTitle(current.label) : F.diffTitle}
      width={800}
      onClose={close}
      onSubmit={submit}
      readOnly={compare}
      submitting={write.isPending}
      extraFooter={progress}
      submitText={F.save}
      error={
        write.error && !conflict
          ? (isApiError(write.error) &&
              write.error.fieldErrors.map((f) => f.message).join(' · ')) ||
            errorText(write.error)
          : undefined
      }
    >
      {hidden ? (
        <Notice type="warning">{F.manifests.secretReview}</Notice>
      ) : (
        <>
          {!compare && <Notice type="info">{F.diffBody}</Notice>}
          <DiffViewer before={before} after={draft} language={language} />
        </>
      )}
    </FormModal>
  )
  return { base, actions, notice, editor, modal }
}
