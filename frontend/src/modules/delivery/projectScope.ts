import { manifestInvalidations } from '@/domain/Manifests/requests'
import { useCallback, useRef, useState } from 'react'
import { toast } from '@/kit'
import { useQueryClient } from '@tanstack/react-query'
import { msg } from '@/i18n'
import { errorText } from '@/lib/query/action'
import { deliveryKeys, generateProjectPlan, updateProjectConfig, type DeliveryProject } from './api'
import { useProjectAction } from './projectActions'
import L from './planMessages.json'

type Candidate = { name: string; dependsOn?: string[] }
export type Dependency = NonNullable<DeliveryProject['outsideDependencies']>[number]

// 未保存的范围只预览直接依赖，补齐时才沿清单逐层展开，遇到台账已有的服务就停止。
export function draftDependencies(
  services: Candidate[],
  selected: Set<string>,
  existing: Set<string>,
) {
  const edges = new Map(services.map((s) => [s.name, s.dependsOn]))
  const required = new Map<string, Required<Dependency>>()
  for (const name of selected) {
    for (const dep of edges.get(name) ?? []) {
      if (selected.has(dep)) continue
      const item = required.get(dep) ?? {
        serviceName: dep,
        inInventory: existing.has(dep),
        requiredBy: [] as string[],
      }
      if (!item.requiredBy.includes(name)) item.requiredBy.push(name)
      required.set(dep, item)
    }
  }
  function include() {
    const names = new Set(selected)
    for (const name of names) {
      for (const dep of edges.get(name) ?? []) {
        if (!existing.has(dep) && edges.has(dep)) names.add(dep)
      }
    }
    return names
  }
  return { checks: [...required.values()], include }
}

type ScopeChoice = {
  selectedServices: string[]
  forceReinstallServices?: string[]
  expectedProjectUpdatedAt?: string
}

function sameNames(expected: string[], stored: string[] = []) {
  const names = new Set(expected)
  return (
    stored.length === names.size &&
    new Set(stored).size === names.size &&
    stored.every((name) => names.has(name))
  )
}

export function selectionMatches(selected: string[], stored?: string[]) {
  return !!stored?.length && sameNames(selected, stored)
}

function matchesScope(choice: ScopeChoice, project: DeliveryProject) {
  return (
    selectionMatches(choice.selectedServices, project.selectedServices) &&
    (choice.forceReinstallServices === undefined ||
      sameNames(choice.forceReinstallServices, project.forceReinstallServices))
  )
}

// 未指定范围默认全选。明确取消全部时保留空草稿，不能提交或生成计划。
// 服务范围和强制重装共用一份草稿，切换步骤时保留未提交的选择。
export function useProjectScope(env: string, id: string, updatedAt?: string, item?: string) {
  const client = useQueryClient()
  const [draft, setDraft] = useState<ScopeChoice | null>(null)
  const [issue, setIssue] = useState('')
  // 生成了计划、还没自动检查过的次数。记在工程这一级，来回切步骤不会重跑
  const [plans, setPlans] = useState(0)
  const checked = useRef(0)
  /** 这份新计划要不要自动检查：只答应一次 */
  const takeCheck = useCallback((plan: number) => {
    if (checked.current === plan) return false
    checked.current = plan
    return true
  }, [])
  const invalidate = [
    deliveryKeys.prechecks(env, id),
    deliveryKeys.projects(env),
    ...manifestInvalidations(env),
  ]
  const save = useProjectAction(
    env,
    id,
    (choice: ScopeChoice) => updateProjectConfig(env, id, choice),
    { errorToast: false, invalidate },
  )
  const generate = useProjectAction(
    env,
    id,
    (expectedProjectUpdatedAt: string | undefined) =>
      generateProjectPlan(env, id, { expectedProjectUpdatedAt }),
    {
      invalidate,
      success: msg.delivery.detail.actionDone.plan,
    },
  )
  const busy = save.isPending || generate.isPending
  const blocked = draft !== null || busy
  // 刷新详情不能把旧草稿移到新版本。只有恢复选择或成功保存后才采用最新时间。
  const revision = draft?.expectedProjectUpdatedAt ?? (updatedAt || undefined)
  const stale = !save.isPending && !!draft?.expectedProjectUpdatedAt && revision !== updatedAt
  const select = (choice: ScopeChoice | null) => {
    if (busy || (stale && choice)) return
    setIssue('')
    setDraft(choice ? { ...choice, expectedProjectUpdatedAt: revision } : null)
  }
  const persist = (choice: ScopeChoice) => {
    const names = choice.selectedServices
    if (busy || stale || !names.length || names.some((name) => !name.trim())) return
    select(choice)
    save.mutate(
      { ...choice, expectedProjectUpdatedAt: revision },
      {
        onError: (error) => setIssue(errorText(error)),
        onSuccess: (result) => {
          // useProjectAction 成功后已等待工程详情刷新。两次返回均须对应当前提交。
          const state = client.getQueryState<DeliveryProject>(deliveryKeys.project(env, id, item))
          const refreshed = state?.data
          if (
            state?.status !== 'success' ||
            !refreshed ||
            refreshed.updatedAt !== result.updatedAt ||
            ![result, refreshed].every(
              (project) =>
                project.id === id && project.envId === env && matchesScope(choice, project),
            )
          ) {
            setIssue(L.mismatch)
            return
          }
          setDraft(null)
          void toast.success(msg.delivery.scene.saved)
        },
      },
    )
  }
  return {
    draft,
    select,
    persist,
    busy,
    stale,
    blocked,
    saving: save.isPending,
    generating: generate.isPending,
    notice:
      (stale && L.scopeChanged) ||
      issue ||
      (save.isPending
        ? L.checking
        : draft === null
          ? ''
          : draft.selectedServices.length
            ? L.saveFirst
            : L.emptySelection),
    error: stale || !!issue || draft?.selectedServices.length === 0,
    plan: (onSuccess: () => void, waitForResult = false) => {
      if (blocked) return
      const done = {
        onSuccess: () => {
          setPlans((n) => n + 1)
          onSuccess()
        },
      }
      if (waitForResult) return generate.mutateAsync(revision, done)
      generate.mutate(revision, done)
    },
    plans,
    takeCheck,
  }
}
export type ProjectScope = ReturnType<typeof useProjectScope>
