import { checkRemoval, containsCustom, removal } from '../legacySteps/model'
import { hostAction } from '../hostOperations/declarations'
import { changes, forWrite, readHostSteps } from '../hostOperations/accounts'
import { useEffect, useState } from 'react'
import { useParams, useSearchParams } from '@/lib/router'
import { useNavigation } from '@/lib/auth'
import { saveAsTemplate as copy, createTemplate, updateTemplate, type DeployTemplate } from '../api'
import {
  checkSaved,
  hasCommon,
  hasRevision,
  product,
  useDetail,
  useIntent,
  useVersions,
  validVersion,
  type Draft,
} from './requests'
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

// 编辑器按环境、应用、模板、版本和修订重新挂载。只在初次读取或自身写入成功后接纳并发凭据。
export function useTemplate(env: string, id?: string) {
  const { version, revision } = useSelection()
  const nav = useNavigation(env)
  const list = useVersions(env, id)
  const detail = useDetail(env, id, { version, revision })
  const [snapshot, setSnapshot] = useState<Snapshot>()
  const intent = useIntent()
  const source = snapshot?.source
  const common = hasCommon(source?.steps)
  const head = list.data?.items.find((item) => item.current)
  const record = detail.data
  const selected = list.data?.items.find((item) => item.version === record?.version)
  const authorized =
    !nav.error &&
    (!nav.data?.environmentId || nav.data.environmentId === env) &&
    !!nav.data?.permissions?.includes('deploy.template:write')

  useEffect(() => {
    if (snapshot || !record || detail.error || detail.isFetching || list.isFetching) return
    const verified =
      !list.error &&
      list.data &&
      list.data.templateId === id &&
      head &&
      head.version === list.data.currentVersion &&
      hasRevision(head.revision) &&
      head.revision === list.data.revision &&
      hasRevision(record.revision) &&
      !!selected &&
      (!!revision || selected.revision === record.revision)
    setSnapshot({
      source: record,
      expectedRevision: verified ? head.revision : undefined,
      current: !!verified && selected === head && !revision,
      protectedSource: product(record) || product(selected) || product(head),
    })
  }, [
    snapshot,
    record,
    detail.error,
    detail.isFetching,
    list.isFetching,
    list.error,
    list.data,
    id,
    head,
    selected,
    revision,
  ])

  const expectedRevision = snapshot?.expectedRevision
  const stale =
    !!expectedRevision &&
    hasRevision(list.data?.revision) &&
    expectedRevision !== list.data.revision
  const canBranch =
    authorized && !!expectedRevision && !snapshot?.protectedSource && !common && !revision
  // 未版本化的旧通用模板只能经专用转换流程新建独立副本，普通保存始终要求 revision。
  const editable =
    !!snapshot?.current || (common && version === undefined && !snapshot?.expectedRevision)
  const readOnly = !authorized || !editable || snapshot?.protectedSource
  const data = source && { ...source, readOnly: !!readOnly }

  async function saveTemplate(
    environment: string,
    target: string | undefined,
    draft: Draft,
    confirmed: string[] = [],
  ) {
    if (environment !== env || !authorized || hasCommon(draft.steps)) throw new Error(L.unverified)
    const disposition = removal(source, draft.steps, confirmed)
    if (!target) {
      if (disposition) throw new Error(L.unverified)
      if (id && (!common || readOnly || !source || draft.name.trim() === source.name.trim()))
        throw new Error(L.common)
      if (!validVersion(draft.version)) throw new Error(L.invalid)
      const saved = await createTemplate(
        env,
        forWrite(draft),
        intent.key(env, id, draft, changes(draft.steps)),
      )
      if (!saved?.id || saved.id === id) throw new Error(L.invalidResponse)
      intent.reset()
      return readHostSteps(saved)
    }
    if (
      common ||
      target !== id ||
      readOnly ||
      !expectedRevision ||
      source?.version !== draft.version
    )
      throw new Error(common ? L.common : L.unverified)
    const base = draft.steps.some((st) => hostAction(st.type))
      ? { baseVersion: source.version }
      : {}
    const saved = await updateTemplate(env, id, {
      ...forWrite(draft),
      ...base,
      ...disposition,
      expectedRevision,
    })
    return checkRemoval(checkSaved(saved, target, draft.version), draft.steps, disposition)
  }

  async function saveAsTemplate(
    environment: string,
    target: string,
    draft: { name: string; version: string },
  ) {
    if (
      !authorized ||
      env !== environment ||
      target !== id ||
      common ||
      !source ||
      containsCustom(source.steps) ||
      !hasRevision(source.revision)
    )
      throw new Error(L.unverified)
    const selection = { version: source.version, revision: source.revision }
    const saved = await copy(
      env,
      target,
      draft,
      selection,
      intent.key(env, target, draft, selection),
    )
    if (!saved?.id || saved.id === id || product(saved)) throw new Error(L.invalidResponse)
    intent.reset()
    return saved
  }

  return {
    data,
    list,
    common,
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
