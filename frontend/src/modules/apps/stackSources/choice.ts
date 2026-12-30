import { useEffect, useMemo, useState } from 'react'
import { useSearchParams } from '@/lib/router'
import { generateStackName } from '../util'
import type { DeployTemplate, RunGroup } from '../api'
import type { TemplateChoice } from '../templatePicker/TemplatePicker'
import { useGroupRecord, useGroupVersions } from '../runGroups/requests'
import { useDetail, useVersions, validVersion } from '../versions/requests'
import M from '../templatePicker/messages.json'

// 打开后固定到选择的版本。不同类型中相同的编号也代表不同部署。
export function useStackChoice(env: string) {
  const [sp, setSp] = useSearchParams()
  const [templateId = '', otherId] = sp.getAll('templateId')
  const [source = 'template', otherSource] = sp.getAll('templateKind')
  const kind = source === 'group' ? ('group' as const) : undefined
  const versions = sp.getAll('templateVersion')
  const invalid =
    otherId !== undefined ||
    versions.length > 1 ||
    otherSource !== undefined ||
    (!kind && source !== 'template')
  const version = invalid ? '' : versions[0]
  const single = useVersions(env, kind ? '' : templateId)
  const groups = useGroupVersions(env, kind ? templateId : '')
  const list = kind ? groups : single
  const currentVersion = list.data?.currentVersion
  const select = (choice: TemplateChoice) =>
    setSp(
      {
        templateId: choice.id,
        templateVersion: choice.version,
        ...(choice.kind ? { templateKind: choice.kind } : {}),
      },
      { replace: true },
    )
  useEffect(() => {
    if (version === undefined && currentVersion)
      setSp(
        { templateId, templateVersion: currentVersion, ...(kind ? { templateKind: kind } : {}) },
        { replace: true },
      )
  }, [version, templateId, kind, currentVersion, setSp])
  const name = useState(() => generateStackName())
  const service = useState('')
  return { kind, templateId, version, list, select, name, service }
}

function asTemplate(group: RunGroup): DeployTemplate | undefined {
  const resolved = group.deployment
  if (
    !resolved?.revision ||
    resolved.members.length !== group.members.length ||
    !resolved.members.length
  )
    return undefined
  return {
    id: group.id,
    version: group.version,
    name: group.name,
    updatedAt: group.updatedAt,
    readOnly: resolved.members.some((member) => !!member.sourceVersionId),
    revision: resolved.revision,
    parameters: resolved.parameters,
    steps: resolved.steps.map((step) => ({
      ...step,
      key: step.key ?? '',
      name: step.name || step.key || step.type,
    })),
  }
}

// 组合一次拿到全部已解析步骤和声明，不在浏览器重新合并各成员的参数。
export function useStackDefinition(
  env: string,
  { kind, version, templateId }: ReturnType<typeof useStackChoice>,
) {
  const id = version === undefined ? '' : templateId
  const single = useDetail(env, kind ? '' : id, { version })
  const enabled = !!(kind && id && version && validVersion(version))
  const grouped = useGroupRecord(env, enabled ? id : '', version)
  const record =
    enabled && !grouped.error && grouped.data?.id === id && grouped.data.version === version
      ? grouped.data
      : undefined
  const group = useMemo(() => record && asTemplate(record), [record])
  if (!kind) return { detail: single, template: single.error ? undefined : single.data }
  const invalid = !!id && (!enabled || (!grouped.isLoading && !grouped.error && !group))
  return {
    detail: grouped,
    template: group,
    deployment: record?.deployment,
    invalid: invalid ? M.invalidGroup : undefined,
  }
}
