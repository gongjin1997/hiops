// 新建和编辑组合模板共用的抽屉：每个成员是一组可增删的字段（FormGroup），不画框。
// “保存”覆盖当前版本，“另存为新版本”保留原版本并切换。
import { useIntent } from '../intent'
import { useRef, useState } from 'react'

import { Plus, Trash2 } from 'lucide-react'
import { msg } from '@/i18n'
import { errorText, useAction } from '@/lib/query/action'
import { isApiError } from '@/lib/request/errors'
import { appsKeys, createRunGroup, type RunGroup, type RunGroupMember } from '../api'
import { deploymentGraph, nextMemberKey, removeMember, renameMember } from '../groupGraph'
import { GroupDiagram } from '../sections/GroupDiagram'
import { MemberTemplate } from '../templatePicker/MemberTemplate'
import { VersionDialog, type VersionFields } from '../versions/VersionControls'
import V from '../versions/messages.json'
import { useGroupDraft, createRunGroupVersion, updateRunGroup, useGroupVersions } from './requests'
import {
  Button,
  ErrorState,
  Field,
  FormDrawer,
  FormGroup,
  IconButton,
  Input,
  Notice,
  Select,
  Textarea,
  toast,
  useConfirm,
} from '@/kit'

const T = msg.apps.templates

const newMember = (key: string): RunGroupMember => ({ key, templateId: '', dependsOn: [] })

export function GroupEditor({
  env,
  group,
  onClose,
}: {
  env: string
  /** 打开时列表读到的内容和修订；别人先改过时保存返回 409，草稿留在抽屉里 */
  group?: RunGroup
  onClose: () => void
}) {
  const confirm = useConfirm()
  const panel = useRef<HTMLDivElement>(null)
  const intent = useIntent()
  const [original] = useState({
    name: group?.name ?? '',
    description: group?.description ?? '',
    members: group?.members ?? [newMember('m1')],
  })
  const [draft, setDraft] = useState(original)
  const [tried, setTried] = useState(false)
  const [branchOpen, setBranchOpen] = useState(false)
  const versions = useGroupVersions(env, group?.id)
  const preview = useGroupDraft(env, draft.members, group)
  const deployment = preview.deployment
  const { members } = draft
  const setMembers = (next: (members: RunGroupMember[]) => RunGroupMember[]) =>
    setDraft((prev) => ({ ...prev, members: next(prev.members) }))
  const patchMember = (index: number, patch: Partial<RunGroupMember>) =>
    setMembers((prev) => prev.map((m, i) => (i === index ? { ...m, ...patch } : m)))

  const body = {
    name: draft.name.trim(),
    description: draft.description.trim(),
    members,
  }
  const invalidate = [
    appsKeys.runGroups(env),
    ...members.map((m) => appsKeys.template(env, m.templateId)),
  ]
  const save = useAction(
    () =>
      group
        ? updateRunGroup(env, group.id, { ...body, expectedRevision: group.revision })
        : createRunGroup(env, body, intent.key(env, body)),
    {
      errorToast: false,
      invalidate,
      success: group ? T.groupSaved : T.groupCreated,
      onSuccess: onClose,
    },
  )
  const branch = useAction(
    async ({ version, description = '' }: VersionFields) => {
      if (!group) return
      const next = {
        ...body,
        version,
        description: description.trim(),
        expectedRevision: group.revision,
      }
      await createRunGroupVersion(env, group.id, next, intent.key(env, group.id, next))
    },
    { errorToast: false, invalidate, success: T.groupBranched, onSuccess: onClose },
  )
  const busy = save.isPending || branch.isPending
  const error = preview.error ?? save.error ?? branch.error
  const nameMissing = tried && !body.name

  const ready = () => {
    if (busy) return false
    setTried(true)
    if (!body.name) return false
    if (!members.length || members.some((m) => !m.templateId)) {
      void toast.error(T.groupNeedMember)
      return false
    }
    if (preview.loading || !deployment) {
      void toast.error(preview.loading ? V.loading : V.readFailed)
      return false
    }
    const issue = deployment.issues?.[0]
    if (issue) void toast.error(issue)
    return !issue
  }
  const submit = async () => {
    if (!ready()) return
    if (
      !group ||
      (await confirm({
        title: T.groupOverwriteTitle(group.name, group.version),
        content: T.groupOverwrite,
        warning: true,
        okText: V.confirm,
      }))
    )
      save.mutate()
  }

  return (
    <>
      <FormDrawer
        open
        title={group ? T.editGroupTitle(group.name, group.version) : T.groupTitle}
        submitText={group ? msg.common.save : msg.common.create}
        size={720}
        dirty={draft !== original}
        error={save.error ? errorText(save.error) : undefined}
        submitting={save.isPending}
        onClose={onClose}
        onSubmit={() => void submit()}
        extraFooter={
          group && (
            <Button
              variant="outline"
              disabled={busy}
              onClick={() => {
                if (ready()) setBranchOpen(true)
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
            error={nameMissing ? msg.common.fieldRequired(T.groupName) : undefined}
          >
            <Input
              value={draft.name}
              aria-invalid={nameMissing}
              onChange={(e) => setDraft({ ...draft, name: e.target.value })}
            />
          </Field>
          <Field label={T.groupDesc}>
            <Textarea
              rows={2}
              value={draft.description}
              onChange={(e) => setDraft({ ...draft, description: e.target.value })}
            />
          </Field>
          {members.map((member, index) => (
            <FormGroup
              key={index}
              title={T.memberTitle(index + 1, member.key)}
              extra={
                members.length > 1 && (
                  <IconButton
                    danger
                    icon={<Trash2 />}
                    label={T.removeMember(index + 1, member.key)}
                    onClick={() => setMembers((prev) => removeMember(prev, index))}
                  />
                )
              }
            >
              <div className="flex flex-col gap-5">
                <MemberTemplate
                  env={env}
                  member={member}
                  name={preview.name(member)}
                  onChange={(choice) => patchMember(index, choice)}
                />
                <div className="grid grid-cols-12 gap-x-6 gap-y-5">
                  <div className="col-span-6 min-w-0 max-md:col-span-12">
                    <Field label={T.groupMemberKey} data-member={String(index)}>
                      <Input
                        value={member.key}
                        onChange={(e) => {
                          const key = e.target.value.trim()
                          setMembers((prev) => renameMember(prev, index, key))
                        }}
                      />
                    </Field>
                  </div>
                  <div className="col-span-6 min-w-0 max-md:col-span-12">
                    <Field label={T.groupMemberDepends}>
                      <Select
                        multiple
                        value={member.dependsOn ?? []}
                        onChange={(deps) => patchMember(index, { dependsOn: deps.map(String) })}
                        options={members
                          .slice(0, index)
                          .filter((m) => m.key)
                          .map((m) => ({ value: m.key, label: m.key }))}
                      />
                    </Field>
                  </div>
                </div>
                {isApiError(error) &&
                  error.fieldErrors
                    .filter((f) => f.field.startsWith('members[' + index + ']'))
                    .map((f) => (
                      <Notice type="error" key={f.field}>
                        {f.message}
                      </Notice>
                    ))}
              </div>
            </FormGroup>
          ))}
          <Button
            variant="dashed"
            className="w-full"
            onClick={() => setMembers((prev) => [...prev, newMember(nextMemberKey(prev))])}
          >
            <Plus />
            {T.groupAddMember}
          </Button>
          {preview.loading ? (
            <Notice>{V.loading}</Notice>
          ) : preview.error ? (
            isApiError(preview.error) && preview.error.fieldErrors.length ? (
              preview.error.fieldErrors
                .filter((f) => !f.field.startsWith('members['))
                .map((f) => (
                  <Notice key={f.field} type="error">
                    {f.message}
                  </Notice>
                ))
            ) : (
              <ErrorState error={preview.error} onRetry={() => void preview.retry()} />
            )
          ) : deployment?.issues?.length ? (
            <Notice type="error">{deployment.issues.join(msg.common.listSep)}</Notice>
          ) : (
            deployment && (
              <GroupDiagram
                columns={deploymentGraph(deployment)}
                onSelect={(index) => {
                  const row = panel.current?.querySelector<HTMLElement>(`[data-member="${index}"]`)
                  row?.scrollIntoView({ block: 'nearest' })
                  row?.querySelector('input')?.focus({ preventScroll: true })
                }}
              />
            )
          )}
        </div>
      </FormDrawer>
      {branchOpen && (
        <VersionDialog
          list={versions}
          description={body.description}
          info={T.groupBranchInfo}
          pending={branch.isPending}
          error={branch.error}
          onEdit={() => {
            if (branch.isError) branch.reset()
          }}
          onClose={() => setBranchOpen(false)}
          onSubmit={(fields) => {
            if (!branch.isPending) branch.mutate(fields)
          }}
        />
      )}
    </>
  )
}
