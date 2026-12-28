import type { DeployStackOpsSaveRequest, StackOpsCheck, StackOpsCommand } from '@/api/schema'
import { useState } from 'react'

import { useAction } from '@/lib/query/action'
import { isApiError, type FieldError } from '@/lib/request/errors'
import { differing, untouched } from '../issues'
import { opsKeys, saveTemplateOps, useTemplateOps } from './requests'
import L from './messages.json'

/**
 * 一个模板版本的运维配置草稿，和模板内容分开保存。改过才有草稿，没改时显示服务端的内容。
 * 能不能保存由服务端核对，一次给出全部问题；改哪一项就清掉哪一项的错误。
 */
export function useOpsDraft(env: string, id: string, version: string, enabled: boolean) {
  const query = useTemplateOps(env, id, version, enabled)
  const [draft, setDraft] = useState<DeployStackOpsSaveRequest>()
  const [issues, setIssues] = useState<FieldError[]>([])
  const { commands = [], statusChecks = [] } = draft ?? query.data ?? {}
  const value = { commands, statusChecks }
  const save = useAction(() => saveTemplateOps(env, id, version, value), {
    errorToast: false,
    success: L.saved,
    invalidate: [opsKeys.template(env, id, version), opsKeys.stacks(env)],
    onSuccess: () => discard(),
  })
  const discard = () => {
    setDraft(undefined)
    setIssues([])
  }
  const edit = (next: DeployStackOpsSaveRequest) => {
    setDraft(next)
    setIssues((prev) => untouched(prev, differing(value, next)))
  }

  return {
    query,
    ...value,
    count: query.data || draft ? commands.length + statusChecks.length : undefined,
    dirty: !!draft,
    pending: save.isPending,
    /** 不属于某个输入框的错误 */
    error: issues.length ? undefined : save.error,
    issues,
    errorOf: (path: string) => issues.find((e) => e.field === path)?.message,
    save: () =>
      save.mutate(undefined, {
        onError: (e) => setIssues(isApiError(e) ? e.fieldErrors : []),
      }),
    discard: () => {
      save.reset()
      discard()
    },
    addCommand: () =>
      edit({
        ...value,
        commands: [
          ...commands,
          { commandName: '', scriptId: '', paramMappings: {}, timeoutSeconds: 300 },
        ],
      }),
    addCheck: () =>
      edit({
        ...value,
        statusChecks: [
          ...statusChecks,
          { name: '', checkType: 'http', config: { method: 'GET' }, timeoutSeconds: 15 },
        ],
      }),
    changeCommand: (index: number, patch: Partial<StackOpsCommand>) =>
      edit({
        ...value,
        commands: commands.map((row, i) => (i === index ? { ...row, ...patch } : row)),
      }),
    changeCheck: (index: number, patch: Partial<StackOpsCheck>) =>
      edit({
        ...value,
        statusChecks: statusChecks.map((row, i) => (i === index ? { ...row, ...patch } : row)),
      }),
    // 增删行以后序号会变，这一类的错误一起清掉。
    removeCommand: (index: number) =>
      edit({ ...value, commands: commands.filter((_, i) => i !== index) }),
    removeCheck: (index: number) =>
      edit({ ...value, statusChecks: statusChecks.filter((_, i) => i !== index) }),
  }
}

export type OpsDraft = ReturnType<typeof useOpsDraft>
