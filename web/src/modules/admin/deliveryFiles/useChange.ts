import { useLayoutEffect, useRef, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'

import { msg } from '@/i18n'
import { isApiError } from '@/lib/request/errors'
import { adminApi, adminKeys, type DeliveryFileEntry } from '../api'
import type { FilesAccess } from './access'
import { fingerprint, validKey, type Directory } from './model'
import { locate, type Located } from './lookup'
import L from './messages.json'
import { toast, useConfirm, useUnsavedGuard } from '@/kit'

const F = msg.admin.env.files
type Draft = {
  kind: 'upload' | 'replace' | 'delete'
  key: string
  entry?: DeliveryFileEntry
  file?: File
}
type Issue = 'conflict' | 'unknown' | 'follow'

export function useChange(access: FilesAccess, view: Directory, move: (d: Directory) => void) {
  const client = useQueryClient()
  const confirm = useConfirm()
  const [draft, setDraft] = useState<Draft>()
  const [error, setError] = useState('')
  const [issue, setIssue] = useState<Issue>()
  const [latest, setLatest] = useState<Located>()
  const [busy, setBusy] = useState(false)
  const running = useRef(false)
  const operation = useRef<AbortController | null>(null)
  const { id } = access
  useLayoutEffect(() => () => operation.current?.abort(), [])
  const dirty = !!draft && (!!draft.file || (draft.kind === 'upload' && draft.key !== view.prefix))
  useUnsavedGuard(dirty && !busy)

  const current = () => {
    const state = client.getQueryState([
      ...adminKeys.envFiles(id, view.prefix, view.page),
      access.key,
    ])
    return (
      access.current() &&
      access.write &&
      view.canWrite &&
      state?.data === view &&
      state.fetchStatus === 'idle' &&
      !state.error &&
      !state.isInvalidated
    )
  }
  function open(next?: Draft) {
    setIssue(undefined)
    setError('')
    setLatest(undefined)
    setDraft(next)
  }
  const update = (patch: Partial<Draft>) => {
    if (draft && !running.current) open({ ...draft, ...patch })
  }
  const validEntry = (entry: DeliveryFileEntry) =>
    !!fingerprint(entry) && view.entries.includes(entry)
  const allowed = (next: Draft) => current() && (!next.entry || validEntry(next.entry))
  const compare = issue === 'conflict' && latest
  const compareOnly = !!issue && issue !== 'conflict'

  async function perform(next: Draft, checkOnly = false, ask = confirm) {
    if (running.current || !allowed(next)) return
    const { kind, key, file } = next
    const remove = kind === 'delete'
    if (!validKey(key)) return setError(L.invalid)
    if (!remove && !file) return setError(F.fileRequired)
    const maximum = latest?.view.maxBytes ?? view.maxBytes
    if (file && maximum && file.size > maximum) return setError(L.large)
    const entry = latest ? latest.entry : next.entry
    const digest = entry && fingerprint(entry)
    if (
      !checkOnly &&
      (compareOnly ||
        (issue === 'conflict' && !latest) ||
        (entry && !digest) ||
        (!entry && kind !== 'upload'))
    )
      return
    const ctrl = new AbortController()
    operation.current = ctrl
    const valid = () => !ctrl.signal.aborted && current()
    running.current = true
    setBusy(true)
    setError('')
    let written = false
    try {
      if (!checkOnly) {
        if (
          entry &&
          !(await ask({
            title: remove ? F.deleteTitle(key) : F.replaceTitle(key),
            content: remove ? F.deleteBody : L.replaceBody,
            okText: remove ? msg.admin.common.delete : F.replace,
            danger: true,
            typeToConfirm: key.slice(key.lastIndexOf('/') + 1),
          }))
        )
          return
        if (!valid()) return
        if (remove && digest) await adminApi.deleteDeliveryFile(id, key, digest, ctrl.signal)
        else if (file && digest)
          await adminApi.replaceDeliveryFile(id, key, digest, file, ctrl.signal)
        else if (file && kind === 'upload')
          await adminApi.uploadDeliveryFile(id, key, file, ctrl.signal)
        else return
        written = true
      }
      if (!valid()) return
      const result = await locate(id, view, key, ctrl.signal, valid)
      if (!valid()) return
      if (checkOnly && !compareOnly) {
        setLatest(result)
        return
      }
      if (
        !checkOnly &&
        (remove
          ? !!result.entry
          : !result.entry || !fingerprint(result.entry) || result.entry.size !== file?.size)
      ) {
        setIssue('follow')
        setDraft(next)
        return
      }
      open()
      move(result.view)
      if (checkOnly) void toast.info(L.readBack)
      else void toast.success(remove ? F.deleted : digest ? F.replaced : F.uploaded)
    } catch (e) {
      if (!valid()) return
      const status = isApiError(e) ? e.status : undefined
      if (
        [401, 403, 404, 409, 503].includes(status ?? 0) ||
        (e instanceof Error && e.message === L.changed)
      ) {
        open()
        access.refresh()
        return
      }
      setDraft(next)
      setLatest(undefined)
      if (written) setIssue('follow')
      else if (checkOnly) setError(L.failed)
      else if (status === 412 || status === 428) setIssue('conflict')
      else if (!status || status < 400 || status >= 500) setIssue('unknown')
      else setError(status === 413 ? L.large : L.rejected)
    } finally {
      running.current = false
      if (!ctrl.signal.aborted) setBusy(false)
    }
  }

  return {
    draft,
    busy,
    dirty,
    issue,
    latest,
    error,
    readOnly:
      !!issue &&
      (!compare || (compare.entry ? !fingerprint(compare.entry) : draft?.kind !== 'upload')),
    close: () => {
      if (!running.current) {
        open()
        if (issue) access.refresh()
      }
    },
    upload: () => {
      if (current()) open({ kind: 'upload', key: view.prefix })
    },
    replace: (entry: DeliveryFileEntry) => {
      if (current() && validEntry(entry)) open({ kind: 'replace', entry, key: entry.key })
    },
    remove: (entry: DeliveryFileEntry) => void perform({ kind: 'delete', key: entry.key, entry }),
    choose: (file?: File) => {
      const auto =
        draft?.kind === 'upload' &&
        (draft.key === view.prefix || draft.key === view.prefix + draft.file?.name)
      update(auto ? { file, key: view.prefix + (file?.name ?? '') } : { file })
    },
    setPath: (key: string) => update({ key }),
    reload: () => {
      if (draft) void perform(draft, true)
    },
    submit: (ask: typeof confirm) => {
      if (draft) void perform(draft, false, ask)
    },
  }
}
