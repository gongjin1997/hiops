import { manifestInvalidations } from '@/domain/Manifests/requests'
import { useState } from 'react'
import { toast } from '@/kit'
import { useQueryClient } from '@tanstack/react-query'
import { msg } from '@/i18n'
import { errorText } from '@/lib/query/action'
import {
  deliveryKeys,
  generateProjectPlan,
  updateProjectConfig,
  type DeliveryProject,
  type PlanItem,
} from './api'
import { useProjectAction } from './projectActions'
import L from './planMessages.json'

type Edge = Pick<PlanItem, 'serviceName' | 'dependsOn'>

// 同一服务可能有多个目标。以本次工程的完整计划核对依赖，不使用当前页、搜索结果或展示层级。
export function outsideDependencies(rows: Edge[]) {
  const names = new Set(rows.map((row) => row.serviceName))
  const missing = new Map<string, Set<string>>()
  for (const row of rows) {
    for (const dep of row.dependsOn ?? []) {
      if (!dep || names.has(dep)) continue
      const group = missing.get(row.serviceName) ?? new Set<string>()
      group.add(dep)
      missing.set(row.serviceName, group)
    }
  }
  return Array.from(missing, ([name, deps]) => ({ name, deps: [...deps] }))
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
  const invalidate = [deliveryKeys.prechecks(env, id), deliveryKeys.projects(env)]
  const save = useProjectAction(
    env,
    id,
    (choice: ScopeChoice) => updateProjectConfig(env, id, choice),
    { errorToast: false, invalidate },
  )
  const generate = useProjectAction(
    env,
    id,
    () => generateProjectPlan(env, id, { expectedProjectUpdatedAt: updatedAt || undefined }),
    {
      invalidate: [...invalidate, ...manifestInvalidations(env)],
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
    plan: (onSuccess: () => void) => {
      if (!blocked) generate.mutate(undefined, { onSuccess })
    },
  }
}
export type ProjectScope = ReturnType<typeof useProjectScope>
