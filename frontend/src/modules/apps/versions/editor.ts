import { useEffect, useState } from 'react'
import { hostAction } from '../hostOperations/declarations'
import { changes, forWrite } from '../hostOperations/accounts'
import { useParams, useSearchParams } from '@/lib/router'
import { usePermissions } from '@/lib/auth'
import { saveAsTemplate as copy, createTemplate, updateTemplate, type DeployTemplate } from '../api'
import { product, useDetail, useIntent, useVersions, validVersion, type Draft } from './requests'
import L from './messages.json'

type Snapshot = {
  source: DeployTemplate
  expectedRevision?: string
  current: boolean
  protectedSource: boolean
}

export function useSelection() {
  const params = useParams()
  const [search] = useSearchParams()
  const value = (name: string) => {
    const query = search.getAll(name)
    if (!query.length) return params[name]
    if (query.length > 1 || (params[name] !== undefined && query[0] !== params[name])) return ''
    return query[0]
  }
  return { version: value('version'), revision: value('revision') }
}

// 编辑器按环境、模板、版本和修订重新挂载。只在初次读取或自身写入成功后接纳并发凭据。
export function useTemplate(env: string, id?: string) {
  const { version, revision } = useSelection()
  const list = useVersions(env, id)
  const detail = useDetail(env, id, { version, revision })
  const [snapshot, setSnapshot] = useState<Snapshot>()
  const intent = useIntent()
  const source = snapshot?.source
  const head = list.data?.items.find((item) => item.current)
  const record = detail.data
  const selected = list.data?.items.find((item) => item.version === record?.version)
  const authorized = usePermissions(env).has('deploy.template:write')

  useEffect(() => {
    if (snapshot || !record || detail.error || detail.isFetching || list.isFetching) return
    // 看的是固定修订，或版本表与内容读到的是同一份，才能据此保存。
    const verified =
      !list.error && !!head && !!selected && (!!revision || selected.revision === record.revision)
    setSnapshot({
      source: record,
      expectedRevision: verified ? head.revision : undefined,
      current: verified && selected === head && !revision,
      protectedSource: product(record) || product(selected) || product(head),
    })
  }, [
    snapshot,
    record,
    detail.error,
    detail.isFetching,
    list.isFetching,
    list.error,
    head,
    selected,
    revision,
  ])

  const expectedRevision = snapshot?.expectedRevision
  const stale = !!expectedRevision && !!list.data && expectedRevision !== list.data.revision
  const canBranch = authorized && !!expectedRevision && !snapshot?.protectedSource && !revision
  const readOnly = !authorized || !snapshot?.current || snapshot.protectedSource
  const data = source && { ...source, readOnly }

  async function saveTemplate(draft: Draft) {
    if (!authorized) throw new Error(L.unverified)
    if (!id) {
      if (!validVersion(draft.version)) throw new Error(L.invalid)
      const saved = await createTemplate(
        env,
        forWrite(draft),
        intent.key(env, draft, changes(draft.steps)),
      )
      intent.reset()
      return saved
    }
    if (readOnly || !expectedRevision || source?.version !== draft.version)
      throw new Error(L.unverified)
    const base = draft.steps.some((st) => hostAction(st.type))
      ? { baseVersion: source.version }
      : {}
    return updateTemplate(env, id, { ...forWrite(draft), ...base, expectedRevision })
  }

  async function saveAsTemplate(draft: { name: string; version: string }) {
    if (!authorized || !id || !source) throw new Error(L.unverified)
    const selection = { version: source.version, revision: source.revision }
    const saved = await copy(env, id, draft, selection, intent.key(env, id, draft, selection))
    intent.reset()
    return saved
  }

  return {
    data,
    list,
    canBranch,
    expectedRevision,
    stale,
    saveTemplate,
    saveAsTemplate,
    frozen: !!revision,
    product: product(source),
    readonlyNotice: revision
      ? L.locked
      : !expectedRevision
        ? L.unverified
        : !product(source)
          ? L.history
          : undefined,
    accept: (saved: DeployTemplate) => {
      if (saved.id === id)
        setSnapshot({
          source: saved,
          expectedRevision: saved.revision,
          current: true,
          protectedSource: product(saved),
        })
    },
    error: !source && detail.error,
    isLoading: !source && !detail.error,
    refetch: () => {
      setSnapshot(undefined)
      void detail.refetch()
      void list.refetch()
    },
  }
}
