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

export function selectionMatches(selected: string[], stored?: string[]) {
  const expected = new Set(selected)
  return (
    !!stored?.length &&
    stored.length === expected.size &&
    new Set(stored).size === expected.size &&
    stored.every((s) => expected.has(s))
  )
}

// 工程的旧空列表代表默认范围。仅当前工程的未保存草稿可表示“明确取消全部”。
// 状态放在工程工作台，两处生成计划入口及跨步骤切换共用。
export function useProjectScope(env: string, id: string) {
  const client = useQueryClient()
  const [draft, setDraft] = useState<string[] | null>(null)
  const [issue, setIssue] = useState('')
  const save = useProjectAction(
    env,
    id,
    (selectedServices: string[]) => updateProjectConfig(env, id, { selectedServices }),
    { errorToast: false },
  )
  const generate = useProjectAction(env, id, () => generateProjectPlan(env, id), {
    invalidate: [deliveryKeys.prechecks(env, id)],
    success: msg.delivery.detail.actionDone.plan,
  })
  const busy = save.isPending || generate.isPending
  const blocked = draft !== null || busy
  const select = (names: string[] | null) => {
    if (busy) return
    setIssue('')
    setDraft(names)
  }
  const persist = (names: string[]) => {
    if (busy || !names.length || names.some((name) => !name.trim())) return
    select(names)
    save.mutate(names, {
      onError: (error) => setIssue(errorText(error)),
      onSuccess: (result) => {
        // useProjectAction 成功后已等待工程详情刷新。两次返回均须对应当前提交。
        const refreshed = client.getQueryData<DeliveryProject>(deliveryKeys.project(env, id))
        if (
          result.id !== id ||
          result.envId !== env ||
          !selectionMatches(names, result.selectedServices) ||
          !selectionMatches(names, refreshed?.selectedServices)
        ) {
          setIssue(L.mismatch)
          return
        }
        setDraft(null)
        void toast.success(msg.delivery.scene.saved)
      },
    })
  }
  return {
    draft,
    select,
    persist,
    busy,
    blocked,
    saving: save.isPending,
    generating: generate.isPending,
    notice:
      issue ||
      (save.isPending
        ? L.checking
        : draft === null
          ? ''
          : draft.length
            ? L.saveFirst
            : L.emptySelection),
    error: !!issue || draft?.length === 0,
    plan: () => {
      if (!blocked) generate.mutate()
    },
  }
}
export type ProjectScope = ReturnType<typeof useProjectScope>
