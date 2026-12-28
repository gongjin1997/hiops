import type {
  RegisteredScriptOption,
  StepInputField,
  StepTypeDescriptor,
  TemplateStep,
} from './api'
import type { FieldError } from '@/lib/request/errors'
import { hostAction, supported } from './hostOperations/declarations'
import { writeId } from './hostOperations/accounts'
import M from './stepMessages.json'
import { apiRegistered, SEND } from './apiStep/rules'
import { registered, UPDATE } from './configUpdates'

export type Config = Record<string, unknown>
export type Issue = { path: string; message: string }
export const text = (value: unknown) => (typeof value === 'string' ? value : '')

export const repositoryId = 'repositoryFileId'
export const repositoryDigest = 'repositoryFileSha256'
// 文件分发的来源：仓库文件编号和摘要，或早期模板里的内联正文
const fileSources = ['content', repositoryId, repositoryDigest]

// 服务端已实现且可供模板编排的类型。环境条件不足可先保存，不开放内部或未实现执行器。
const known = new Set([
  'script',
  'sendFile',
  'sqlTool',
  'startStep',
  'sleepStep',
  'containerDeploy',
])
export const editableType = (type: string) =>
  known.has(type) || type === SEND || type === UPDATE || hostAction(type)
export const hasUnsupportedType = (steps?: (TemplateStep | { stepType: string })[]) =>
  !!steps?.some((step) => {
    // 产品文件用 stepType 加直接属性。编辑器用 type 和 config，禁止两者混用。
    if ('stepType' in step)
      return 'type' in step || typeof step.stepType !== 'string' || !editableType(step.stepType)
    return !editableType(step.type)
  })
export const deploymentBlocked = (steps?: TemplateStep[]) =>
  !steps?.some((st) => !st.disable) || hasUnsupportedType(steps)
export function declaredFields(d?: StepTypeDescriptor) {
  if (d && hostAction(d.type)) return supported(d) ? d.inputFields : undefined
  if (d?.type === SEND) return apiRegistered(d) ? d.inputFields : undefined
  if (d?.type === UPDATE) return registered(d) ? d.inputFields : undefined
  if (!d || !known.has(d.type)) return
  // #100 的 startStep 只有公共字段。#120 会显式返回空数组。
  if (d.type === 'startStep') return d.inputFields ?? []
  if (!Array.isArray(d.inputFields) || !d.inputFields.length) return
  return d.inputFields
}

export const stepLabel = (key: string) => (Object.hasOwn(M, key) ? M[key as keyof typeof M] : key)
export function required(field: StepInputField, config: Config) {
  return field.required || field.requiredFor?.some((key) => !!config[key])
}

const aliases: Record<string, string> = {
  hostInfos: 'hosts',
  executeUser: 'execUser',
  path: 'targetPath',
  script: 'scriptContent',
  scriptParams: 'params',
  sleepSecond: 'seconds',
}
export function configKey(key: string, config: Config) {
  if (key in config) return key
  return Object.keys(aliases).find((name) => aliases[name] === key && name in config) ?? key
}

export function fieldPath(path: string) {
  if (fileSources.includes(path.replace(/^config\./, ''))) return 'file-source'
  return path
    .replace(/^config\./, '')
    .replace(/^[^.[\]]+/, (k) => (Object.hasOwn(aliases, k) ? aliases[k] : k))
}

export function fieldError(issues: Issue[], ...keys: string[]) {
  return issues
    .filter((issue) => keys.includes(fieldPath(issue.path)))
    .map((issue) => issue.message)
    .join(' ')
}

export function changed(config: Config, key: string, value: unknown) {
  const next = { ...config }
  if (value == null || value === '') delete next[key]
  else next[key] = value
  return next
}

export function isApproved(script: RegisteredScriptOption) {
  return (
    !!script.id &&
    script.status === 'approved' &&
    !script.digestMismatch &&
    !!script.scriptName &&
    !!script.sha256 &&
    /^[\da-f]{64}$/i.test(script.sha256)
  )
}

export function scriptConfig(config: Config, script?: RegisteredScriptOption) {
  const next = { ...config }
  for (const k of [
    'scriptId',
    'scriptContent',
    'script',
    'scriptDigest',
    'scriptName',
    'scriptType',
  ])
    delete next[k]
  if (script) {
    next.scriptId = script.id
    if (script.executeUser) {
      delete next.executeUser
      next.execUser = script.executeUser
    }
  } else {
    next.scriptType = 'shell'
    next.scriptContent = ''
  }
  return next
}

export function replaceSql(config: Config, key: string, value: string) {
  const next = { ...config }
  for (const k of ['sqlContent', 'sqlFile', 'kittingFile', 'sqlVersion', 'forceExecute'])
    delete next[k]
  if (key !== 'sqlContent') next.forceExecute = false
  next[key] = value
  return next
}

export function replaceFile(config: Config, file: { id: string; sha256: string }) {
  const next = { ...config }
  if ('path' in next && !('targetPath' in next)) next.targetPath = next.path
  for (const k of ['path', ...fileSources]) delete next[k]
  next[repositoryId] = file.id
  next[repositoryDigest] = file.sha256
  return next
}

// 保留未改动字段的拒绝信息。步骤移位后按对象身份定位，删除或替换后不借用原索引。
export function remainingIssues(errors: FieldError[], old: TemplateStep[], next: TemplateStep[]) {
  return errors.flatMap((issue) => {
    const match = /^steps\[(\d+)\]\.(.+)$/.exec(issue.field)
    if (!match) return []
    const index = Number(match[1])
    const step = old[index]
    if (!step) return []
    const moved = next.indexOf(step)
    if (moved >= 0) return [{ ...issue, field: 'steps[' + moved + '].' + match[2] }]
    const edited = next[index]
    if (!edited || step.type !== edited.type || step.key !== edited.key) return []
    const path = fieldPath(match[2])
    const key = path.split(/[.[\]]/)[0]
    const read = (row: TemplateStep) => {
      const cfg = row.config ?? {}
      const name = configKey(key, cfg)
      if (name in cfg || match[2].startsWith('config.')) return cfg[name]
      if (path.startsWith('policy.')) return row.policy?.[path.slice(7) as keyof typeof row.policy]
      return row[key as keyof TemplateStep]
    }
    const before = read(step)
    const after = read(edited)
    if (hostAction(step.type)) {
      if (key === 'password' && writeId(step.config) !== writeId(edited.config)) return []
      const file = /^fileParams\[(\d+)\](?:\.(\w+))?$/.exec(path)
      if (file && Array.isArray(before) && Array.isArray(after)) {
        const i = +file[1]
        const movedRow = after.indexOf(before[i])
        if (movedRow >= 0)
          return [
            {
              ...issue,
              field: issue.field.replace(/fileParams\[\d+\]/, 'fileParams[' + movedRow + ']'),
            },
          ]
        if (!file[2] || before.length !== after.length) return []
        const cells = ['mode', 'owner'].includes(file[2]) ? ['mode', 'owner'] : [file[2]]
        return cells.every((k) => before[i]?.[k] === after[i]?.[k]) ? [issue] : []
      }
    }
    if (step.type === SEND) {
      if (key === 'config' && step.config !== edited.config) return []
      if (
        ['ruleId', 'authType', 'apiUrl'].includes(key) &&
        ['ruleId', 'authType', 'apiUrl'].some((k) => step.config?.[k] !== edited.config?.[k])
      )
        return []
      if (key === 'timeoutSeconds' && step.policy?.timeoutSeconds !== edited.policy?.timeoutSeconds)
        return []
      if (key === 'execMachine' && step.policy !== edited.policy) return []
      if (key === 'successTexts' && Array.isArray(before) && Array.isArray(after)) {
        const row = /^successTexts\[(\d+)\]$/.exec(path)
        if (row)
          return before.length === after.length && before[+row[1]] === after[+row[1]] ? [issue] : []
      }
    }
    const cell = /\[(\d+)\]\.(pid|confId|name|key|type|revision|value)$/.exec(path)
    if (cell && Array.isArray(before) && Array.isArray(after)) {
      const i = Number(cell[1])
      if (
        key === 'configs' &&
        ['pid', 'confId', 'key', 'name', 'type'].some((k) => before[i]?.[k] !== after[i]?.[k])
      )
        return []
      return before.length === after.length && before[i]?.[cell[2]] === after[i]?.[cell[2]]
        ? [issue]
        : []
    }
    if (
      ['scriptId', 'scriptContent', 'scriptType', 'scriptDigest', 'scriptName'].includes(key) &&
      ['scriptId', 'script', 'scriptContent', 'scriptType', 'scriptDigest'].some(
        (k) => step.config?.[k] !== edited.config?.[k],
      )
    )
      return []
    if (
      ['file-source', 'sqlFile', 'sqlContent', 'kittingFile'].includes(key) &&
      [...fileSources, 'sqlFile', 'sqlContent', 'kittingFile'].some(
        (k) => step.config?.[k] !== edited.config?.[k],
      )
    )
      return []
    return before === after ? [issue] : []
  })
}
