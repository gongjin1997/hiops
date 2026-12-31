// 启动运行组：选版本，核对编排图，填合并后的参数。
import { useIntent } from '../intent'
import { useRef, useState } from 'react'
import { useNavigate } from '@/lib/router'

import { msg } from '@/i18n'
import { envHref, productionConfirmMeta, useCurrentEnvironment } from '@/lib/env'
import { errorText, useAction } from '@/lib/query/action'
import { enc } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import { labelOf } from '@/lib/status'
import { appsKeys, executeRunGroup, type RunGroup } from '../api'
import L from '../groupText.json'
import { mergeGroupParameters, stackValues, type Override } from '../parameters'
import PM from '../parameterMessages.json'
import { GroupDiagram } from '../sections/GroupDiagram'
import { StackParameterRow, ValueHint } from '../sections/ParameterFields'
import { useGroupPreview } from '../versions/GroupVersions'
import V from '../versions/messages.json'
import { GroupVersionSelect } from './GroupVersionSelect'
import { useGroupAt, useGroupVersions } from './requests'
import {
  ErrorState,
  Field,
  FormDrawer,
  FormSection,
  Hint,
  Input,
  Notice,
  toast,
  useConfirm,
  useErrorFocus,
} from '@/kit'

const T = msg.apps.templates
const S = msg.apps.stacks.createPage
const PT = msg.apps.editor.params.types

export function GroupStart({
  env,
  group,
  onClose,
}: {
  env: string
  group: RunGroup
  onClose: () => void
}) {
  const navigate = useNavigate()
  const confirm = useConfirm()
  const prod = productionConfirmMeta(useCurrentEnvironment().env, env)
  const intent = useIntent()
  const versions = useGroupVersions(env, group.id)
  const [version, setVersion] = useState(group.version)
  const { members = [], revision, query } = useGroupAt(env, group, version)
  const preview = useGroupPreview(env, members)
  const loading = preview.loading || query.isFetching
  const locked = loading || !!query.error || !revision || !preview.runnable
  const [name, setName] = useState('')
  const [service, setService] = useState('')
  // 启动参数：合并成员模板声明的参数（与服务端同一规则），只提交手动填写的值。
  const [overrides, setOverrides] = useState(new Map<string, Override>())
  const [tried, setTried] = useState(false)
  const { params, conflicts } = mergeGroupParameters(preview.members)
  const { rows, inputs } = stackValues(params, overrides)
  const missingRequired = rows.filter((r) => r.param.required && r.missing)

  const start = useAction(
    (confirmEnvironment?: string) => {
      const body = {
        version,
        expectedRevision: revision,
        name: name.trim() || undefined,
        serviceName: service.trim() || undefined,
        parameters: inputs,
        confirmEnvironment,
      }
      return executeRunGroup(env, group.id, body, intent.key(env, group.id, body))
    },
    {
      invalidate: [
        appsKeys.records(env),
        appsKeys.runGroups(env),
        ...members.map((m) => appsKeys.template(env, m.templateId)),
      ],
      success: V.accepted,
      errorToast: false,
      onSuccess: (stack) => {
        onClose()
        navigate(envHref(env, `apps/records/stacks/${enc(stack.id)}`))
      },
    },
  )
  const errors = isApiError(start.error) ? start.error.fieldErrors : []
  const body = useRef<HTMLDivElement>(null)
  const showErrors = useErrorFocus(body, start.error)
  const submit = async () => {
    if (locked || start.isPending) return
    setTried(true)
    showErrors()
    if (conflicts.size) return void toast.error(T.execConflicts)
    if (missingRequired.length) return void toast.error(S.missingParams(missingRequired.length))
    if (rows.some((r) => r.invalid)) return void toast.error(PM.boolInvalid)
    if (
      prod.isProd &&
      !(await confirm({
        title: T.execGroupTitle(group.name),
        content: V.groupRule,
        okText: T.execute,
        ...prod.confirmProps,
      }))
    )
      return
    start.mutate(prod.confirmEnvironment)
  }

  return (
    <FormDrawer
      open
      readOnly={locked}
      error={start.error ? errorText(start.error) : undefined}
      title={T.execGroupTitle(group.name)}
      submitText={T.execute}
      submitting={start.isPending}
      dirty={overrides.size > 0 || !!name || !!service}
      onClose={onClose}
      onSubmit={() => void submit()}
    >
      <div ref={body}>
        <div className="flex flex-col gap-6">
          {(versions.data?.items.length ?? 0) > 1 && (
            <Field label={T.execVersion} help={T.execVersionHint}>
              <GroupVersionSelect
                list={versions}
                value={version}
                onChange={(value) => {
                  start.reset()
                  setVersion(value)
                }}
              />
            </Field>
          )}
          {query.error ? (
            <ErrorState error={query.error} onRetry={() => void query.refetch()} />
          ) : loading ? (
            <Notice>{V.loading}</Notice>
          ) : (
            locked && <Notice type="warning">{L.locked}</Notice>
          )}
          <div className="grid grid-cols-12 gap-x-6 gap-y-5">
            <div className="col-span-6 min-w-0 max-md:col-span-12">
              <Field label={T.execStackName}>
                <Input value={name} disabled={locked} onChange={(e) => setName(e.target.value)} />
              </Field>
            </div>
            <div className="col-span-6 min-w-0 max-md:col-span-12">
              <Field label={T.execServiceName}>
                <Input
                  value={service}
                  disabled={locked}
                  onChange={(e) => setService(e.target.value)}
                />
              </Field>
            </div>
          </div>
        </div>
        {!locked && (
          <>
            <FormSection topic="params" hint={rows.length ? T.execParamsHint : T.execParamsEmpty}>
              {T.execParams}
            </FormSection>
            {rows.map(({ param, value, override, missing }) => {
              const types = conflicts.get(param.key)
              const error =
                errors.find((e) => e.field === 'parameters.' + param.key)?.message ||
                (types &&
                  T.execParamConflict(types.map((t) => labelOf(PT, t, 'apps.paramType')))) ||
                (tried && param.required && missing ? PM.missingRequired : undefined)
              const change = (next?: string) => {
                start.reset()
                setOverrides((prev) => {
                  const updated = new Map(prev)
                  if (next === undefined) updated.delete(param.key)
                  else updated.set(param.key, { type: param.type, value: next })
                  return updated
                })
              }
              return (
                <StackParameterRow
                  key={param.key}
                  env={env}
                  param={param}
                  value={value}
                  error={error}
                  onChange={change}
                  hints={
                    <>
                      <Hint>{T.execParamFrom(param.members)}</Hint>
                      <ValueHint param={param} override={override} missing={missing} />
                    </>
                  }
                  reset={
                    override !== undefined
                      ? {
                          onClick: () => change(),
                          label: param.defaultValue ? msg.common.restoreDefault : PM.reset,
                        }
                      : undefined
                  }
                />
              )
            })}
          </>
        )}
        {/* 先填要填的，执行顺序放在后面核对 */}
        {!query.error && !loading && (
          <>
            <FormSection topic="schedule">{T.execPreview}</FormSection>
            <GroupDiagram columns={preview.columns} />
          </>
        )}
      </div>
    </FormDrawer>
  )
}
