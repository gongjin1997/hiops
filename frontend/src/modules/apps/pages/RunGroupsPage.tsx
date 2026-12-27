// 运行分组（页面设计「运行分组」，列表模式，D51）：把几个部署模板的指定版本编在一起，作为一次组合执行启动。
// 应用部署下的独立菜单；新建和编辑共用一个抽屉，每个成员是一组可增删的字段（FormGroup），不画框。
// 运行组有版本：“保存”覆盖当前版本，“另存为新版本”保留原版本并切换；启动执行时可以选历史版本。
import { useRef, useState } from 'react'
import { useNavigate } from '@/lib/router'

import { Plus, Trash2 } from 'lucide-react'
import { msg } from '@/i18n'
import { usePermissions } from '@/lib/auth'
import { envHref, productionConfirmMeta, useCurrentEnvironment } from '@/lib/env'
import { errorText, useAction } from '@/lib/query/action'
import { labelOf } from '@/lib/status'
import { enc } from '@/lib/request/client'
import { isApiError } from '@/lib/request/errors'
import { appsKeys, createRunGroup, executeRunGroup, type RunGroup } from '../api'
import { GroupDetail } from '../runGroups/GroupDetail'
import {
  createRunGroupVersion,
  deleteRunGroup,
  updateRunGroup,
  useGroupAt,
  useGroupVersions,
} from '../runGroups/requests'
import { VersionDialog, type VersionFields } from '../versions/VersionControls'
import { mergeGroupParameters, paramKind, stackValues, type Override } from '../parameters'
import PM from '../parameterMessages.json'
import { StackParameterRow, ValueHint } from '../sections/ParameterFields'
import { nextMemberKey, removeMember, renameMember } from '../groupGraph'
import { GroupDiagram } from '../sections/GroupDiagram'
import W from '../legacySteps/messages.json'
import { useGroupPreview } from '../versions/GroupVersions'
import { MemberTemplate } from '../memberTemplates/MemberTemplate'
import { memberPayload, useMemberPreview, type DraftMember } from '../memberTemplates/draft'
import M from '../memberTemplates/messages.json'
import { useIntent } from '../versions/requests'
import V from '../versions/messages.json'
import L from '../groupText.json'
import { EnvironmentGate } from './EnvironmentGate'
import { useTemplateLists } from './templateLists'
import P from './templateListMessages.json'
import {
  Button,
  type Column,
  DataTable,
  ErrorState,
  Field,
  FormDrawer,
  FormGroup,
  FormSection,
  Hint,
  IconButton,
  Input,
  Mono,
  NameLink,
  Notice,
  RowActions,
  Select,
  Textarea,
  Time,
  TIME_WIDTH,
  toast,
  useConfirm,
  useDraftChanges,
  useErrorFocus,
} from '@/kit'

const T = msg.apps.templates
const S = msg.apps.stacks.createPage
const PT = msg.apps.editor.params.types

export function RunGroupsPage() {
  return (
    <EnvironmentGate>
      {(env, app) => <EnvironmentRunGroups key={JSON.stringify([env, app])} env={env} />}
    </EnvironmentGate>
  )
}

function EnvironmentRunGroups({ env }: { env: string }) {
  const navigate = useNavigate()
  const perms = usePermissions(env)
  const confirm = useConfirm()
  const current = useCurrentEnvironment().env
  const prod = productionConfirmMeta(current, env)
  const groupIntent = useIntent()
  const branchIntent = useIntent()
  const execIntent = useIntent()
  const canWrite = !perms.error && perms.has('deploy.template:write')
  const canExec = !perms.error && perms.has('deploy.stack:execute')
  const { templates, groups, list, search, pagination, limited } = useTemplateLists(
    env,
    current?.appId,
    'run-groups',
    canWrite,
  )

  const panel = useRef<HTMLDivElement>(null)
  const [detailId, setDetailId] = useState<string>()
  const detail = groups.data?.items.find((group) => group.id === detailId)
  const [rgOpen, setRgOpen] = useState(false)
  const members = useDraftChanges(rgOpen)
  const [rgName, setRgName] = useState('')
  const [rgTried, setRgTried] = useState(false)
  const [rgDesc, setRgDesc] = useState('')
  const [rgMembers, setRgMembers] = useState<DraftMember[]>([])
  // 正在编辑的运行组（列表读到的当前版本和修订）；为空时抽屉是新建
  const [editing, setEditing] = useState<RunGroup | null>(null)
  const [branchOpen, setBranchOpen] = useState(false)
  const editVersions = useGroupVersions(env, rgOpen && canWrite ? editing?.id : undefined)

  const [execTarget, setExecTarget] = useState<RunGroup | null>(null)
  const [execVersion, setExecVersion] = useState<string>()
  const execHistory = !!execTarget?.version && !!execVersion && execVersion !== execTarget.version
  const execAt = useGroupAt(
    env,
    canExec ? execTarget?.id : undefined,
    execHistory ? execVersion : undefined,
  )
  const execVersions = useGroupVersions(
    env,
    canExec && execTarget?.version ? execTarget.id : undefined,
  )
  const execMembers = execHistory ? execAt.data?.members : execTarget?.members
  const stored = useGroupPreview(env, canExec ? (execMembers ?? []) : [], true)
  const groupLocked = stored.loading || stored.invalid || !execMembers?.length
  const [execName, setExecName] = useState('')
  const [execService, setExecService] = useState('')
  // 启动参数：合并成员模板声明的参数（与服务端同一规则），只提交手动填写的值。
  const [overrides, setOverrides] = useState(new Map<string, Override>())
  const [execTried, setExecTried] = useState(false)
  const { params: groupParams, conflicts } = mergeGroupParameters(stored.members)
  const { rows: paramRows, inputs } = stackValues(groupParams, overrides)
  const missingRequired = paramRows.filter((r) => r.param.required && r.missing)

  const groupBody = () => ({
    name: rgName.trim(),
    description: rgDesc.trim(),
    members: rgMembers.map(memberPayload),
  })
  const groupKeys = [
    appsKeys.runGroups(env),
    ...rgMembers.map((m) => appsKeys.template(env, m.templateId)),
  ]
  const closeGroup = () => {
    setRgOpen(false)
    setBranchOpen(false)
    setEditing(null)
    setRgName('')
    setRgDesc('')
    setRgMembers([])
  }
  const doCreateGroup = useAction(
    async () => {
      const body = groupBody()
      const group = await createRunGroup(env, body, groupIntent.key(env, body))
      if (!group?.id) throw new Error(V.invalidResponse)
      return group
    },
    {
      errorToast: false,
      invalidate: groupKeys,
      success: T.groupCreated,
      onSuccess: () => {
        groupIntent.reset()
        closeGroup()
      },
    },
  )
  // 覆盖当前版本。修订是打开抽屉时列表读到的，别人先改过时服务端返回 409，草稿留在抽屉里。
  const doSaveGroup = useAction(
    async () => {
      if (!editing?.revision) throw new Error(V.unverified)
      return updateRunGroup(env, editing.id, { ...groupBody(), expectedRevision: editing.revision })
    },
    { errorToast: false, invalidate: groupKeys, success: T.groupSaved, onSuccess: closeGroup },
  )
  const doBranch = useAction(
    async (fields: VersionFields) => {
      if (!editing?.revision) throw new Error(V.unverified)
      const body = {
        ...groupBody(),
        version: fields.version,
        description: (fields.description ?? '').trim(),
        expectedRevision: editing.revision,
      }
      return createRunGroupVersion(env, editing.id, body, branchIntent.key(env, editing.id, body))
    },
    {
      errorToast: false,
      invalidate: groupKeys,
      success: T.groupBranched,
      onSuccess: () => {
        branchIntent.reset()
        closeGroup()
      },
    },
  )
  const doDelete = useAction((r: RunGroup) => deleteRunGroup(env, r.id, r.revision), {
    errorToast: false,
    invalidate: [appsKeys.runGroups(env)],
    success: T.groupDeleted,
    onSuccess: (_, r) => setDetailId((id) => (id === r.id ? undefined : id)),
  })
  const groupError = doCreateGroup.error ?? doSaveGroup.error ?? doBranch.error
  const groupBusy = doCreateGroup.isPending || doSaveGroup.isPending || doBranch.isPending

  const doExecGroup = useAction(
    async (v: {
      name?: string
      serviceName?: string
      confirmEnvironment?: string
      parameters?: Record<string, string>
    }) => {
      if (!canExec || !execTarget?.id || groupLocked) throw new Error(V.unavailable)
      const body = execVersion ? { ...v, version: execVersion } : v
      const result = await executeRunGroup(
        env,
        execTarget.id,
        body,
        execIntent.key(env, execTarget.id, body),
      )
      if (!result?.id) throw new Error(V.invalidResponse)
      return result
    },
    {
      invalidate: [
        appsKeys.stacks(env),
        appsKeys.runGroups(env),
        ...(execMembers ?? []).map((m) => appsKeys.template(env, m.templateId)),
      ],
      success: V.accepted,
      errorToast: false,
      onSuccess: (stack) => {
        execIntent.reset()
        setExecTarget(null)
        navigate(envHref(env, `apps/stacks/${enc(stack.id)}`))
      },
    },
  )

  const rangeHint = limited && (
    <Notice
      action={
        list.page > 1 && (
          <Button variant="outline" size="sm" onClick={() => list.setPage(1)}>
            {P.first}
          </Button>
        )
      }
    >
      {list.filtered ? P.limitedSearch : P.limited}
    </Notice>
  )

  const execErrors = isApiError(doExecGroup.error) ? doExecGroup.error.fieldErrors : []
  const execBody = useRef<HTMLDivElement>(null)
  const showExecErrors = useErrorFocus(execBody, doExecGroup.error)
  const submitExec = async () => {
    if (!canExec || groupLocked || doExecGroup.isPending || !execTarget) return
    setExecTried(true)
    showExecErrors()
    if (conflicts.size) return void toast.error(T.execConflicts)
    if (missingRequired.length) return void toast.error(S.missingParams(missingRequired.length))
    if (paramRows.some((r) => r.invalid)) return void toast.error(PM.boolInvalid)
    if (
      prod.isProd &&
      !(await confirm({
        title: T.execGroupTitle(execTarget.name),
        content: V.groupRule,
        okText: T.execute,
        ...prod.confirmProps,
      }))
    )
      return
    doExecGroup.mutate({
      name: execName.trim() || undefined,
      serviceName: execService.trim() || undefined,
      ...(Object.keys(inputs).length ? { parameters: inputs } : {}),
      confirmEnvironment: prod.confirmEnvironment,
    })
  }
  const preview = useMemberPreview(env, rgOpen && canWrite ? rgMembers : [])
  const initial = templates.data?.items[0]
  const newMember = (key: string) => ({
    key,
    templateId: initial?.id ?? '',
    label: initial?.name,
    dependsOn: [],
  })
  const resetGroupActions = () => {
    doCreateGroup.reset()
    doSaveGroup.reset()
    doBranch.reset()
    setBranchOpen(false)
    setRgTried(false)
  }
  // 编辑沿用列表读到的当前版本：成员只存了模板版本号，模板名和修订由成员字段读到后补上。
  const openEdit = (r: RunGroup) => {
    resetGroupActions()
    setEditing(r)
    setRgName(r.name)
    setRgDesc(r.description ?? '')
    setRgMembers((r.members ?? []).map((m) => ({ ...m, dependsOn: m.dependsOn ?? [] })))
    setRgOpen(true)
  }
  const openExec = (r: RunGroup) => {
    doExecGroup.reset()
    setExecName('')
    setExecService('')
    setOverrides(new Map())
    setExecTried(false)
    setExecVersion(r.version)
    setExecTarget(r)
  }
  const opsCol: Column<RunGroup> = {
    key: 'ops',
    title: T.groupCols.actions,
    width: canExec && canWrite ? 192 : canWrite ? 136 : 104,
    render: (_, r) => (
      <RowActions
        actions={[
          canExec && { key: 'exec', label: T.execute, onClick: () => openExec(r) },
          canWrite && { key: 'edit', label: T.edit, onClick: () => openEdit(r) },
          canWrite && {
            key: 'delete',
            label: T.deleteGroup,
            danger: true,
            onClick: () =>
              void confirm({
                title: T.deleteGroupTitle(r.name),
                content: T.deleteGroupBody,
                okText: T.deleteGroup,
                danger: true,
                typeToConfirm: prod.isProd ? r.name : undefined,
                onOk: () => doDelete.mutateAsync(r),
              }),
          },
        ]}
      />
    ),
  }
  const cols: Column<RunGroup>[] = [
    {
      key: 'name',
      title: T.groupCols.name,
      render: (_, r) => <NameLink onClick={() => setDetailId(r.id)}>{r.name}</NameLink>,
    },
    {
      key: 'ver',
      title: T.groupCols.version,
      width: 96,
      render: (_, r) => (r.version ? <Mono>{r.version}</Mono> : msg.common.empty),
    },
    {
      key: 'cnt',
      title: T.groupCols.members,
      width: 84,
      align: 'right',
      render: (_, r) => String(r.members?.length ?? 0),
    },
    {
      key: 'desc',
      title: T.groupCols.description,
      dataIndex: 'description',
      ellipsis: true,
      render: (v) => (v ? String(v) : msg.common.empty),
    },
    {
      key: 'upd',
      title: T.groupCols.updatedAt,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.updatedAt} />,
    },
    ...(canExec || canWrite ? [opsCol] : []),
  ]

  const readyGroup = () => {
    if (!canWrite || groupBusy) return false
    if (!rgName.trim()) {
      setRgTried(true)
      return false
    }
    if (rgMembers.length === 0 || rgMembers.some((m) => !m.templateId)) {
      void toast.error(T.groupNeedMember)
      return false
    }
    if (
      preview.loading ||
      preview.invalid ||
      preview.changed ||
      rgMembers.some((m) => !m.templateVersion || !m.revision)
    ) {
      void toast.error(preview.loading ? V.loading : V.readFailed)
      return false
    }
    const problem = preview.columns.find((col) => col.error)
    if (problem) {
      void toast.error(problem.label + ' · ' + problem.error)
      return false
    }
    return true
  }
  const submitGroup = async () => {
    if (!readyGroup()) return
    if (!editing) {
      doCreateGroup.mutate()
      return
    }
    if (
      await confirm({
        title: T.groupOverwriteTitle(editing.name, editing.version ?? ''),
        content: T.groupOverwrite,
        warning: true,
        okText: V.confirm,
      })
    )
      doSaveGroup.mutate()
  }

  const editMembers = (change: (prev: DraftMember[]) => DraftMember[]) => {
    members.markDirty()
    setRgMembers(change)
  }

  return (
    <>
      <DataTable<RunGroup>
        id="apps.runGroups"
        toolbar={{
          search: { ...search, placeholder: T.searchGroup },
          filtered: list.filtered,
          onReset: list.reset,
          updatedAt: groups.query.dataUpdatedAt,
          onRefresh: () => void groups.query.refetch(),
          refreshing: groups.query.isFetching,
          actions: canWrite ? (
            <Button
              onClick={() => {
                resetGroupActions()
                setEditing(null)
                setRgName('')
                setRgDesc('')
                setRgMembers([newMember('m1')])
                setRgOpen(true)
              }}
            >
              <Plus />
              {T.addGroup}
            </Button>
          ) : undefined,
        }}
        notice={rangeHint}
        {...pagination}
        columns={cols}
        data={groups.data?.items}
        rowKey={(r) => r.id}
        query={groups.query}
        noMatch={list.filtered && { title: P.noGroups, onClear: list.reset }}
        empty={{ title: T.groupEmpty, description: T.groupEmptyDesc }}
      />
      <FormDrawer
        open={!!detail}
        title={detail?.name || L.title}
        readOnly
        size={720}
        onClose={() => setDetailId(undefined)}
        onSubmit={() => setDetailId(undefined)}
      >
        {detail && (
          <GroupDetail key={detail.id + (detail.revision ?? '')} env={env} group={detail} />
        )}
      </FormDrawer>
      <FormDrawer
        open={rgOpen && canWrite}
        dirty={
          members.dirty ||
          rgName !== (editing?.name ?? '') ||
          rgDesc !== (editing?.description ?? '')
        }
        error={
          (doCreateGroup.error ?? doSaveGroup.error)
            ? errorText(doCreateGroup.error ?? doSaveGroup.error)
            : undefined
        }
        title={editing ? T.editGroupTitle(editing.name, editing.version) : T.groupTitle}
        size={720}
        submitting={doCreateGroup.isPending || doSaveGroup.isPending}
        onClose={() => setRgOpen(false)}
        onSubmit={() => void submitGroup()}
        extraFooter={
          editing && (
            <Button
              variant="outline"
              disabled={groupBusy}
              onClick={() => {
                if (readyGroup()) setBranchOpen(true)
              }}
            >
              {V.branch}
            </Button>
          )
        }
      >
        <div className="flex flex-col gap-6" ref={panel}>
          <Field
            label={T.groupName}
            required
            error={rgTried && !rgName.trim() ? msg.common.fieldRequired(T.groupName) : undefined}
          >
            <Input
              value={rgName}
              aria-invalid={!!(rgTried && !rgName.trim())}
              onChange={(e) => setRgName(e.target.value)}
            />
          </Field>
          <Field label={T.groupDesc}>
            <Textarea rows={2} value={rgDesc} onChange={(e) => setRgDesc(e.target.value)} />
          </Field>
          {rgMembers.map((mem, idx) => (
            <FormGroup
              key={idx}
              title={T.memberTitle(idx + 1, mem.key)}
              extra={
                rgMembers.length > 1 && (
                  <IconButton
                    danger
                    icon={<Trash2 />}
                    label={T.removeMember(idx + 1, mem.key)}
                    onClick={() => editMembers((prev) => removeMember(prev, idx))}
                  />
                )
              }
            >
              {rgOpen && canWrite && (
                <MemberTemplate
                  env={env}
                  member={mem}
                  onEdit={members.markDirty}
                  key={mem.templateId}
                  onChange={(value) =>
                    setRgMembers((prev) =>
                      prev.map((m, i) =>
                        i === idx && m.templateId === mem.templateId
                          ? { ...value, key: m.key, dependsOn: m.dependsOn }
                          : m,
                      ),
                    )
                  }
                />
              )}
              <div className="grid grid-cols-12 gap-x-6 gap-y-5">
                <div className="col-span-6 min-w-0">
                  <Field label={T.groupMemberKey} data-member={String(idx)}>
                    <Input
                      value={mem.key}
                      onChange={(e) =>
                        editMembers((prev) => renameMember(prev, idx, e.target.value.trim()))
                      }
                    />
                  </Field>
                </div>
                <div className="col-span-6 min-w-0">
                  <Field label={T.groupMemberDepends}>
                    <Select
                      multiple
                      value={mem.dependsOn ?? []}
                      onChange={(deps) =>
                        editMembers((prev) =>
                          prev.map((m, i) =>
                            i === idx ? { ...m, dependsOn: deps.map(String) } : m,
                          ),
                        )
                      }
                      options={rgMembers
                        .slice(0, idx)
                        .filter((m) => !!m.key)
                        .map((x) => ({ value: x.key, label: x.key }))}
                    />
                  </Field>
                </div>
              </div>
              {isApiError(groupError) &&
                groupError.fieldErrors
                  .filter((f) => f.field.startsWith('members[' + idx + ']'))
                  .map((f) => (
                    <Notice type="error" key={f.field}>
                      {f.message}
                    </Notice>
                  ))}
            </FormGroup>
          ))}
          <Button
            variant="dashed"
            className="w-full"
            onClick={() => editMembers((prev) => [...prev, newMember(nextMemberKey(prev))])}
          >
            <Plus />
            {T.groupAddMember}
          </Button>
          {preview.changed && <Notice type="error">{M.changed}</Notice>}
          {preview.loading ? (
            <Notice>{V.loading}</Notice>
          ) : (
            !!preview.columns.length && (
              <GroupDiagram
                columns={preview.columns}
                onSelect={(idx) => {
                  const row = panel.current?.querySelector<HTMLElement>(`[data-member="${idx}"]`)
                  row?.scrollIntoView({ block: 'nearest' })
                  row?.querySelector('input')?.focus({ preventScroll: true })
                }}
              />
            )
          )}
        </div>
      </FormDrawer>
      {rgOpen && editing && branchOpen && (
        <VersionDialog
          list={editVersions}
          description={rgDesc.trim()}
          info={T.groupBranchInfo}
          pending={doBranch.isPending}
          error={doBranch.error}
          onEdit={() => {
            if (doBranch.isError) doBranch.reset()
          }}
          onClose={() => setBranchOpen(false)}
          onSubmit={(fields) => {
            if (!doBranch.isPending) doBranch.mutate(fields)
          }}
        />
      )}
      <FormDrawer
        open={canExec && execTarget !== null}
        readOnly={groupLocked}
        error={doExecGroup.error ? errorText(doExecGroup.error) : undefined}
        title={execTarget ? T.execGroupTitle(execTarget.name) : ''}
        submitText={T.execute}
        submitting={doExecGroup.isPending}
        dirty={overrides.size > 0 || !!execName || !!execService}
        onClose={() => setExecTarget(null)}
        onSubmit={() => void submitExec()}
      >
        {execTarget && (
          <div ref={execBody}>
            <div className="flex flex-col gap-6">
              {(execVersions.data?.items.length ?? 0) > 1 && (
                <Field label={T.execVersion} help={T.execVersionHint}>
                  <Select
                    className="min-w-[10rem] max-w-[14rem] tabular-nums"
                    value={execVersion}
                    onChange={(value) => {
                      if (doExecGroup.isError) doExecGroup.reset()
                      setExecVersion(value)
                    }}
                    options={execVersions.data?.items.map((v) => ({
                      value: v.version,
                      label: v.version + (v.current ? ' · ' + V.current : ''),
                    }))}
                  />
                </Field>
              )}
              {execAt.error ? (
                <ErrorState error={execAt.error} onRetry={() => void execAt.refetch()} />
              ) : stored.loading || (execHistory && !execAt.data) ? (
                <Notice>{V.loading}</Notice>
              ) : (
                <>
                  {groupLocked && <Notice type="warning">{W.group}</Notice>}
                  <GroupDiagram columns={stored.columns} />
                </>
              )}
              <div className="grid grid-cols-12 gap-x-6 gap-y-5">
                <div className="col-span-6 min-w-0">
                  <Field label={T.execStackName}>
                    <Input
                      value={execName}
                      disabled={groupLocked}
                      onChange={(e) => setExecName(e.target.value)}
                    />
                  </Field>
                </div>
                <div className="col-span-6 min-w-0">
                  <Field label={T.execServiceName}>
                    <Input
                      value={execService}
                      disabled={groupLocked}
                      onChange={(e) => setExecService(e.target.value)}
                    />
                  </Field>
                </div>
              </div>
            </div>
            {!stored.loading && !groupLocked && (
              <>
                <FormSection>{T.execParams}</FormSection>
                {!paramRows.length ? (
                  <Hint>{T.execParamsEmpty}</Hint>
                ) : (
                  <>
                    <Hint>{T.execParamsHint}</Hint>
                    {paramRows.map(({ param, value, override, missing }) => {
                      const types = conflicts.get(param.key)
                      const server = execErrors.find(
                        (e) => e.field === 'parameters.' + param.key,
                      )?.message
                      const error =
                        server ||
                        (types
                          ? T.execParamConflict(types.map((t) => labelOf(PT, t, 'apps.paramType')))
                          : undefined) ||
                        (execTried && param.required && missing ? PM.missingRequired : undefined)
                      const change = (next?: string) => {
                        if (doExecGroup.isError) doExecGroup.reset()
                        setOverrides((prev) => {
                          const updated = new Map(prev)
                          if (next === undefined) updated.delete(param.key)
                          else updated.set(param.key, { type: paramKind(param), value: next })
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
              </>
            )}
          </div>
        )}
      </FormDrawer>
    </>
  )
}
