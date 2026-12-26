import { useState } from 'react'

import { isValidSha256 } from '../util'
import { Picker } from './Picker'
import { selectTargets, type Scope, type Target } from './scope'
import type { FileCheck } from './requests'
import { useScope, type Access } from './useScope'
import L from './messages.json'
import { Button, Checkbox, Field, FormModal, Hint, Input, Notice, Segmented } from '@/kit'

type Props = Access & { onClose: () => void; onRun: (targets: Target[], file?: FileCheck) => void }

/** 和服务端同一条规则：规整过的绝对路径。 */
export function validPath(path: string) {
  return (
    path.startsWith('/') &&
    path.length <= 1024 &&
    !/[\\\p{Cc}]/u.test(path) &&
    path
      .slice(1)
      .split('/')
      .every((s) => s && s !== '.' && s !== '..')
  )
}

/** sha256sum 直接给 64 位摘要，带不带 sha256: 前缀都收。 */
export function parseDigest(value: string) {
  const digest = value
    .trim()
    .toLowerCase()
    .replace(/^sha256:/, '')
  return isValidSha256(digest) ? 'sha256:' + digest : undefined
}

export function Setup({ env, allowed, onClose, onRun }: Props) {
  const scope = useScope({ env, allowed })
  const [mode, setMode] = useState<Scope>('all')
  const [marked, setMarked] = useState(new Set<string>())
  const [picking, pick] = useState(false)
  const [withFile, setWithFile] = useState(false)
  const [path, setPath] = useState('')
  const [sha, setSha] = useState('')
  const [error, setError] = useState<string>()
  const hosts = scope.hosts ?? []
  const chosen = selectTargets(hosts, mode, marked)
  const ready = chosen.filter((h) => h.binding)
  const blocked = chosen.length - ready.length

  function submit() {
    if (!allowed() || picking || scope.loading || scope.error || !hosts.length) return
    if (!chosen.length) return setError(L.nothing)
    if (!withFile) return onRun(chosen)
    const sha256 = parseDigest(sha)
    if (!validPath(path.trim())) return setError(L.pathError)
    if (!sha256) return setError(L.shaError)
    onRun(chosen, { path: path.trim(), sha256 })
  }

  return (
    <FormModal
      open
      title={L.start}
      onClose={onClose}
      onSubmit={submit}
      readOnly={!!scope.loading || !!scope.error || !hosts.length}
      submitText={chosen.length && !ready.length ? L.blockedSubmit : L.submit}
      error={scope.error ? undefined : error}
    >
      <div className="flex flex-col gap-4">
        {scope.error ? (
          <div className="flex flex-col gap-2">
            <Notice type="error">{scope.error}</Notice>
            <Button variant="outline" onClick={() => void scope.load()}>
              {L.scopeRefresh}
            </Button>
          </div>
        ) : (
          <>
            <Field label={L.scope} required>
              <Segmented<Scope>
                block
                value={mode}
                onChange={(next) => {
                  setError(undefined)
                  setMode(next)
                }}
                options={[
                  { value: 'all', label: L.all },
                  { value: 'selected', label: L.selected },
                ]}
              />
              {mode === 'selected' && (
                <Button variant="outline" disabled={!hosts.length} onClick={() => pick(true)}>
                  {L.choose} {marked.size || ''}
                </Button>
              )}
            </Field>
            {scope.loading ? (
              <span role="status">{scope.loading}</span>
            ) : !hosts.length ? (
              <Notice>{L.none}</Notice>
            ) : (
              <div className="flex flex-col gap-1">
                <div className="flex flex-wrap items-center gap-2">
                  <strong>
                    {L.planCount} {chosen.length} {L.count}
                  </strong>
                  <Hint>
                    {L.targetsReady} {ready.length} {L.count}
                  </Hint>
                  {!!blocked && (
                    <Hint>
                      {L.unconfirmed} {blocked} {L.count}
                    </Hint>
                  )}
                </div>
                {!!blocked && <Hint>{L.blockedHint}</Hint>}
              </div>
            )}
            {!!hosts.length && (
              <Field label={L.check} required>
                <div className="flex flex-wrap items-center gap-2">
                  <Checkbox checked disabled>
                    {L.reply}
                  </Checkbox>
                  <Checkbox
                    checked={withFile}
                    onChange={(next) => {
                      setError(undefined)
                      setWithFile(next)
                    }}
                  >
                    {L.digest}
                  </Checkbox>
                </div>
                <Hint>{L.digestHint}</Hint>
              </Field>
            )}
            {withFile && !!hosts.length && (
              <div className="flex flex-col gap-2">
                <Field label={L.filePath} required>
                  <Input
                    aria-label={L.filePath}
                    value={path}
                    placeholder={L.pathLabel}
                    onChange={(e) => {
                      setPath(e.target.value)
                      setError(undefined)
                    }}
                  />
                </Field>
                <Field label={L.sha} required help={L.shaHelp}>
                  <Input
                    aria-label={L.sha}
                    value={sha}
                    onChange={(e) => {
                      setSha(e.target.value)
                      setError(undefined)
                    }}
                  />
                </Field>
              </div>
            )}
            <Hint>{L.plan}</Hint>
          </>
        )}
      </div>
      {picking && !scope.error && (
        <Picker
          hosts={hosts}
          value={marked}
          onClose={() => pick(false)}
          onConfirm={(ids) => {
            setMarked(ids)
            setError(undefined)
            pick(false)
          }}
        />
      )}
    </FormModal>
  )
}
