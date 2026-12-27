import { ApiError, isApiError } from '@/lib/request/errors'
import type { TemplateStep } from '../api'
import { hostAction, rowField } from './declarations'
import M from './messages.json'

// 限制错误路径，不将后端回传的值或未知字段名放进草稿、通知或日志。
export function hostError(err: unknown, steps: TemplateStep[]) {
  if (!steps.some((st) => hostAction(st.type))) return err
  if (!isApiError(err)) return new Error(M.rejected)
  const fields = err.fieldErrors.map((issue) => {
    const match = /^steps\[(\d+)\](?:\.(.+))?$/.exec(issue.field)
    if (!match) {
      const safe =
        /^(?:name|code|description|revision|version|expectedRevision|parameters(?:\[\d+\](?:\.[A-Za-z]+)?)?)$/.test(
          issue.field,
        )
      return { field: safe ? issue.field : 'steps', message: M.server }
    }
    const step = steps[Number(match[1])]
    const root = 'steps[' + match[1] + '].'
    if (!step) return { field: 'steps', message: M.server }
    if (!hostAction(step.type)) {
      const safe = /^(?:config\.)?[A-Za-z]+(?:\[\d+\])?(?:\.[A-Za-z]+)?$/.test(match[2])
      return { field: root + (safe ? match[2] : 'config'), message: M.server }
    }
    let key = (match[2] ?? '').replace(/^config\./, '')
    if (rowField(step.type, key)) key = 'fileParams[0].' + key
    if (key === 'passwordSet') key = 'password'
    if (key === 'timeOut' || key === 'timeoutSeconds') key = 'policy.timeoutSeconds'
    const valid =
      /^(?:hosts|execUser|groupName|userName|password|gid|fileParams(?:\[\d+\](?:\.(?:filePath|srcPath|destPath|oldStr|newStr|mode|owner))?)?)$/
    const field = /^(?:type|key|name|policy\.timeoutSeconds)$/.test(key)
      ? key
      : valid.test(key)
        ? 'config.' + key
        : 'config'
    return {
      field: root + field,
      message: key === 'password' ? M.newPassword : key === 'execUser' ? M.account : M.server,
    }
  })
  const message = err.status === 403 ? M.denied : err.status === 409 ? M.conflict : M.rejected
  return new ApiError(err.status, message, '', { fields })
}
